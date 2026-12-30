// SPDX-License-Identifier: Apache-2.0

package pgbackrest

import (
	"errors"
	"os"
	"testing"
)

func TestReplaceConfig(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/pgbackrest.conf"
	drain := func() error { return nil }
	if changed, err := replaceConfig(path, "first", drain); err != nil || !changed {
		t.Fatal(changed, err)
	}
	original, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	blocked := errors.New("blocked")
	fail := func() error { return blocked }
	if changed, err := replaceConfig(path, "first", fail); changed || err != nil {
		t.Fatal("drained for identical content")
	}
	if changed, err := replaceConfig(path, "second", fail); changed || !errors.Is(err, blocked) {
		t.Fatal("ignored drain failure")
	}
	old, err := os.ReadFile(path) //nolint:gosec // Test-owned temporary file.
	if err != nil || string(old) != "first" {
		t.Fatal("changed original before drain")
	}
	if changed, err := replaceConfig(path, "second", drain); err != nil || !changed {
		t.Fatal(changed, err)
	}
	current, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(original, current) || current.Mode().Perm() != 0o600 {
		t.Fatal("expected fresh private file")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("leaked temporary file")
	}
}
