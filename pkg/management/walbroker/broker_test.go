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
	must(t, os.WriteFile(binary, []byte("#!/bin/sh\necho \"$*\" >> \"$CALLS\"\n"+script), 0o700)) //nolint:gosec // Test executable.
	runner, err := pgbackrest.NewRunner(binary, []string{"CALLS=" + data + "/calls"})
	must(t, err)
	b := New(runner, data, "primary")
	c := &apiv1.Cluster{}
	c.Name = "branch"
	c.Status.CurrentPrimary = b.pod
	c.Spec.Backup = &apiv1.BackupConfiguration{PgBackRest: &apiv1.PgBackRestConfiguration{Repository: &apiv1.PgBackRestRepository{}}}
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
