// SPDX-License-Identifier: Apache-2.0

package upgrade

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/xataio/xata-cnpg/pkg/management/walbroker"
	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
)

func TestWALUpgradeGate(t *testing.T) {
	b := walbroker.New(nil, "/pgdata", "pod")
	push, _ := b.Acquire(false)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, err := b.DrainForUpgrade(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if _, code := b.Acquire(false); code != walrpc.Busy {
		t.Fatalf("lost existing push: %s", code)
	}
	get, code := b.Acquire(true)
	if code != walrpc.OK {
		t.Fatal("timeout did not reopen admission")
	}
	get.Release()
	done := make(chan error, 1)
	go func() { _, err := b.DrainForUpgrade(t.Context()); done <- err }()
	until := time.After(time.Second)
	for {
		if _, code := b.Acquire(false); code == walrpc.Upgrading {
			break
		}
		select {
		case <-until:
			t.Fatal("admission did not close")
		case <-time.After(time.Millisecond):
		}
	}
	push.Release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, code := b.Acquire(true); code != walrpc.Upgrading {
		t.Fatal("old manager reopened")
	}
}
