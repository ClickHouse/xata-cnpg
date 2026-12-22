// SPDX-License-Identifier: Apache-2.0

package walbroker

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
)

const recoveryLog = "pg_wal/RECOVERYXLOG"

func TestDestinationMatrix(t *testing.T) {
	b, _ := fixture(t, "")
	absolute := b.data + "/pg_wal/" + segment
	for _, name := range []string{
		segment, segment + ".partial", "00000001.history", history,
		"0000000a.history", "pg_wal/" + segment, "../" + segment, segment + "\n", segment + ".backup",
	} {
		valid := name == segment || name == segment+".partial" || name == "00000001.history"
		if walrpc.ValidName(name, true) != valid || walrpc.ValidName(name, false) != (valid || name == history) {
			t.Errorf("wrong name classification: %q", name)
		}
		if !valid {
			continue
		}
		for _, rewind := range []bool{false, true} {
			op := Operation{broker: b, restore: true, rewind: rewind}
			for _, path := range []string{
				absolute, absolute + "A", volume + "/" + segment, recoveryLog, "pg_wal/RECOVERYHISTORY",
				"pg_wal//RECOVERYXLOG", "pg_wal/./RECOVERYXLOG", "/pg_wal/RECOVERYXLOG",
			} {
				want := (path == absolute && rewind && name == segment) ||
					(path == recoveryLog && strings.HasPrefix(name, segment)) ||
					(path == "pg_wal/RECOVERYHISTORY" && name == "00000001.history")
				if (op.destination(walrpc.RestoreRequest{WALName: name, DestinationPath: path}) != "") != want {
					t.Errorf("name=%s destination=%s rewind=%t", name, path, rewind)
				}
			}
		}
	}
	op := Operation{broker: b, restore: true, rewind: true, applied: identity{separate: true}}
	if op.destination(walrpc.RestoreRequest{WALName: segment, DestinationPath: volume + "/" + segment}) != segment {
		t.Fatal("rejected separate volume")
	}
}

func TestStagedGet(t *testing.T) {
	for _, tt := range []struct {
		name, script string
		code         walrpc.Code
		want         string
	}{
		{"success", `echo new > "$5"`, walrpc.OK, "new\n"},
		{"failed", `echo partial > "$5"; exit 27`, walrpc.Internal, "old"},
		{"temporary output", `echo partial > "$5.tmp"; exit 27`, walrpc.Internal, "old"},
		{"directory", `mkdir "$5"`, walrpc.Internal, "old"},
		{"nested output", `set -e
mkdir -p "$5/nested/subdir"
echo incomplete > "$5/nested/subdir/file"
ln -s "$(dirname "$CALLS")/pg_wal" "$5/nested/link"
exit 27`, walrpc.Internal, "old"},
		{"missing", `exit 1`, walrpc.NotFound, "old"},
		{"unexpected status", `exit 2`, walrpc.Internal, "old"},
		{"repository error", `exit 27`, walrpc.Internal, "old"},
		{"no output", `exit 0`, walrpc.Internal, "old"},
		{"symlink", `ln -s /dev/null "$5"`, walrpc.Internal, "old"},
		{"hardlink", `ln "$CALLS" "$5"`, walrpc.Internal, "old"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, c := fixture(t, tt.script)
			path := b.data + "/" + recoveryLog
			must(t, os.WriteFile(path, []byte("old"), 0o600))
			op, _ := b.Acquire(true)
			defer op.Release()
			got := op.Run(context.Background(), c, walrpc.RestoreRequest{WALName: segment, DestinationPath: recoveryLog})
			if got != tt.code {
				t.Fatalf("got %s want %s", got, tt.code)
			}
			content, err := os.ReadFile(path) //nolint:gosec // Test-owned temporary file.
			must(t, err)
			if string(content) != tt.want {
				t.Fatalf("unexpected publication %q", content)
			}
			files, err := os.ReadDir(b.data + "/pg_wal")
			must(t, err)
			for _, file := range files {
				if strings.HasPrefix(file.Name(), ".restore-") {
					t.Fatal("leaked staging directory")
				}
			}
		})
	}
}

func TestCleanupDepthLimit(t *testing.T) {
	b, _ := fixture(t, "")
	root, err := openWAL(b.data, false)
	must(t, err)
	defer root.Close()
	must(t, os.MkdirAll(root.path+"/stage"+strings.Repeat("/child", maxCleanupDepth+1), 0o700))
	stage, err := root.child("stage")
	must(t, err)
	defer stage.Close()
	if err := stage.cleanup(); !errors.Is(err, errCleanupLimit) {
		t.Fatalf("expected cleanup limit, got %v", err)
	}
}

func TestRejectLinks(t *testing.T) {
	b, c := fixture(t, "exit 0")
	path := b.data + "/pg_wal/" + segment
	must(t, os.Link(path, path+".link"))
	if b.DrainPush(context.Background(), c, path) == nil {
		t.Fatal("accepted hard link")
	}
	must(t, os.Remove(path))
	must(t, os.Symlink(path+".link", path))
	if b.DrainPush(context.Background(), c, path) == nil {
		t.Fatal("accepted symlink")
	}
	must(t, os.Remove(path))
	must(t, os.Mkdir(path, 0o700))
	if b.DrainPush(context.Background(), c, path) == nil {
		t.Fatal("accepted directory")
	}
	must(t, os.Rename(b.data+"/pg_wal", b.data+"/other"))
	must(t, os.Symlink(b.data+"/other", b.data+"/pg_wal"))
	for _, separate := range []bool{true, false} {
		if _, err := openWAL(b.data, separate); err == nil {
			t.Fatal("followed unexpected link")
		}
	}
}

func TestRewindLease(t *testing.T) {
	b, c := fixture(t, `echo restored > "$5"`)
	req := walrpc.RestoreRequest{WALName: segment, DestinationPath: b.data + "/pg_wal/" + segment}
	check := func(want walrpc.Code) {
		op, _ := b.Acquire(true)
		defer op.Release()
		if got := op.Run(context.Background(), c, req); got != want {
			t.Fatalf("got %s want %s", got, want)
		}
	}
	check(walrpc.Invalid)
	end, err := b.BeginRewind()
	must(t, err)
	if _, err := b.DrainForUpgrade(context.Background()); err == nil {
		t.Fatal("upgrade during rewind")
	}
	check(walrpc.OK)
	end()
	check(walrpc.Invalid)
}

func TestConcurrentDestinationReplacement(t *testing.T) {
	b, c := fixture(t, `echo output > "$5"
ln -s "$CALLS" "$(dirname "$CALLS")/pg_wal/RECOVERYXLOG"`)
	op, _ := b.Acquire(true)
	defer op.Release()
	req := walrpc.RestoreRequest{WALName: segment, DestinationPath: recoveryLog}
	if code := op.Run(t.Context(), c, req); code != walrpc.Internal {
		t.Fatal(code)
	}
	target, err := os.Readlink(b.data + "/" + recoveryLog)
	must(t, err)
	if target != b.data+"/calls" {
		t.Fatal("overwrote a replaced destination")
	}
}
