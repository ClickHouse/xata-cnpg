// SPDX-License-Identifier: Apache-2.0

package walbroker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apiv1 "github.com/xataio/xata-cnpg/api/v1"
	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
	"github.com/xataio/xata-cnpg/pkg/pgbackrest"
	"github.com/xataio/xata-cnpg/pkg/utils"
)

const (
	segment = "000000010000000000000003"
	history = segment + ".00000028.backup"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T, script string) (*Broker, *apiv1.Cluster) {
	t.Helper()
	data, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	must(t, os.MkdirAll(data+"/pg_wal/archive_status", 0o700))
	must(t, os.WriteFile(data+"/pg_wal/"+segment, []byte("segment"), 0o600))
	binary := data + "/fixture"
	// #nosec G306 -- executable test fixture.
	must(t, os.WriteFile(binary, []byte("#!/bin/sh\necho \"$*\" >> \"$CALLS\"\n"+script), 0o700))
	runner, err := pgbackrest.NewRunner(binary, []string{"CALLS=" + data + "/calls"})
	must(t, err)
	b := New(runner, data, "primary")
	c := &apiv1.Cluster{}
	c.Name = "branch"
	c.Status.CurrentPrimary = b.pod
	c.Spec.Backup = &apiv1.BackupConfiguration{
		PgBackRest: &apiv1.PgBackRestConfiguration{Repository: &apiv1.PgBackRestRepository{}},
	}
	b.applied = configuration(c)
	return b, c
}

func TestEmptyHistoryRepair(t *testing.T) {
	for _, tt := range []struct {
		name         string
		failures     int
		ready, empty bool
		calls        int
		wantErr      bool
	}{
		{"retry", 1, true, true, 2, false},
		{"second failure", 2, true, true, 2, true},
		{"missing marker", 1, false, true, 1, true},
		{"nonempty", 1, true, false, 1, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, _ := fixture(t, fmt.Sprintf(`if [ "$(wc -l < "$CALLS")" -le %d ]; then
 echo "ERROR: [029]: size of WAL segment '%s' is 0"
 exit 29
fi`, tt.failures, history))
			path := b.data + "/pg_wal/"
			marker := path + "archive_status/" + history
			if tt.ready {
				must(t, os.WriteFile(marker+".ready", nil, 0o600))
			}
			var data []byte
			if !tt.empty {
				data = []byte("history")
			}
			must(t, os.WriteFile(path+history, data, 0o600))
			op, _ := b.Acquire(false)
			defer op.Release()
			dir, err := openWAL(b.data, false)
			must(t, err)
			defer dir.Close()
			if tt.empty {
				must(t, op.archive(context.Background(), dir, history))
			}
			err = op.archive(context.Background(), dir, segment)
			var cmd *pgbackrest.CommandError
			if (err != nil) != tt.wantErr || tt.wantErr && !errors.As(err, &cmd) {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tt.ready && !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("missing marker error: %v", err)
			}
			calls, err := os.ReadFile(b.data + "/calls")
			must(t, err)
			if strings.Count(string(calls), "\n") != tt.calls {
				t.Fatalf("calls: %s", calls)
			}
			_, err = os.Stat(marker + ".done")
			if (err == nil) != (tt.calls == 2) {
				t.Fatalf("unexpected marker: %v", err)
			}
		})
	}
}

func TestSuspended(t *testing.T) {
	b, c := fixture(t, "exit 1")
	c.Annotations = map[string]string{utils.PgBackRestSuspended: "enabled"}
	b.Disable()
	req := walrpc.RestoreRequest{WALName: segment, DestinationPath: "pg_wal/RECOVERYXLOG"}
	for restore, want := range map[bool]walrpc.Code{false: walrpc.OK, true: walrpc.NotFound} {
		op, _ := b.Acquire(restore)
		got := op.Run(context.Background(), c, req)
		op.Release()
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	}
}

func TestFormerPrimaryDrain(t *testing.T) {
	b, c := fixture(t, `if [ "$(wc -l < "$CALLS")" -eq 1 ]; then echo FileMissingError; exit 103; fi`)
	c.Status.CurrentPrimary = "other"
	op, _ := b.Acquire(false)
	if op.Run(t.Context(), c, walrpc.RestoreRequest{WALName: segment}) != walrpc.NotPrimary {
		t.Fatal("accepted former primary")
	}
	op.Release()
	path := b.data + "/pg_wal/" + segment
	for _, bad := range []string{
		segment, "pg_wal/" + segment, "/other/pg_wal/" + segment,
		b.data + "/pg_wal/./" + segment,
	} {
		if b.DrainPush(t.Context(), c, bad) == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	must(t, b.DrainPush(t.Context(), c, path))
	calls, err := os.ReadFile(b.data + "/calls")
	must(t, err)
	if strings.Count(string(calls), "archive-push "+path) != 2 || strings.Count(string(calls), "stanza-create") != 1 {
		t.Fatalf("calls: %s", calls)
	}
}

func TestPartialLinkIsManagerOnly(t *testing.T) {
	b, c := fixture(t, `test "$4" -ef "${4%.partial}"`)
	c.Status.TargetPrimary = b.pod
	path := b.data + "/pg_wal/" + segment
	partial := path + ".partial"
	must(t, os.Link(path, partial))
	op, _ := b.Acquire(false)
	req := walrpc.RestoreRequest{WALName: segment + ".partial"}
	if code := op.Run(t.Context(), c, req); code == walrpc.OK {
		t.Fatal("accepted an untrusted hard link")
	}
	op.Release()
	if err := b.ArchivePartial(t.Context(), c, segment); err == nil {
		t.Fatal("accepted multiply linked source")
	}
	must(t, os.Remove(partial))
	for _, name := range []string{segment + ".partial", "../" + segment, "00000001.history"} {
		if err := b.ArchivePartial(t.Context(), c, name); !errors.Is(err, errLayout) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	must(t, b.ArchivePartial(t.Context(), c, segment))
	if _, err := os.Lstat(partial); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("partial link leaked")
	}
}

func TestReplacementBarrier(t *testing.T) {
	b, c := fixture(t, "exit 0")
	push, _ := b.Acquire(false)
	get, _ := b.Acquire(true)
	if _, code := b.Acquire(false); code != walrpc.Busy {
		t.Fatalf("duplicate: %s", code)
	}
	c.Generation++
	next := configuration(c)
	done := make(chan error, 1)
	go func() {
		_, err := b.apply(t.Context(), next, func(drain func() error) (bool, error) { return true, drain() })
		done <- err
	}()
	until := time.After(2 * time.Second)
	for {
		_, code := b.Acquire(true)
		if code == walrpc.NotReady {
			break
		}
		select {
		case <-until:
			t.Fatal("admission did not close")
		case <-time.After(time.Millisecond):
		}
	}
	if _, err := b.DrainForUpgrade(t.Context()); err == nil {
		t.Fatal("upgrade during config change")
	}
	push.Release()
	select {
	case err := <-done:
		t.Fatalf("did not wait for restore: %v", err)
	default:
	}
	get.Release()
	must(t, <-done)
	op, _ := b.Acquire(false)
	defer op.Release()
	if op.applied != next {
		t.Fatal("stale configuration")
	}
	c.Generation++
	req := walrpc.RestoreRequest{WALName: segment}
	if op.Run(t.Context(), c, req) != walrpc.NotReady {
		t.Fatal("accepted unapplied generation")
	}
}

func TestRecoveryLifetime(t *testing.T) {
	normal, _ := fixture(t, `echo "$AWS_ROLE_ARN" > "$5"`)
	b, err := NewRestore(normal.runner, normal.data, "")
	must(t, err)
	if _, code := b.Acquire(true); code != walrpc.NotReady {
		t.Fatal("admitted before installation")
	}
	const role = "arn:aws:iam::123456789012:role/source"
	runner, err := normal.runner.ForRecovery(&apiv1.PgBackRestRepository{S3: &apiv1.PgBackRestS3{RoleARN: role}})
	must(t, err)
	end, err := b.install(t.Context(), runner, "source")
	must(t, err)
	if op, _ := b.Acquire(false); op != nil {
		t.Fatal("admitted archive")
	}
	if _, err := b.BeginRewind(); err == nil {
		t.Fatal("admitted rewind")
	}
	op, _ := b.Acquire(true)
	req := walrpc.RestoreRequest{WALName: segment, DestinationPath: recoveryLog}
	if code := op.Run(t.Context(), nil, req); code != walrpc.OK {
		t.Fatal(code)
	}
	content, err := os.ReadFile(b.data + "/" + recoveryLog)
	must(t, err)
	if string(content) != role+"\n" {
		t.Fatal("wrong source role")
	}
	done := make(chan struct{})
	go func() { end(); close(done) }()
	select {
	case <-op.source.ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("no cancellation")
	}
	select {
	case <-done:
		t.Fatal("teardown before response")
	default:
	}
	op.Release()
	<-done
	if _, code := b.Acquire(true); code != walrpc.NotReady {
		t.Fatal("source still available")
	}
}
