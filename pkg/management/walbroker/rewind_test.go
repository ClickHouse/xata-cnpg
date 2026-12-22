// SPDX-License-Identifier: Apache-2.0

package walbroker

import (
	"errors"
	"testing"
	"testing/synctest"

	apiv1 "github.com/xataio/xata-cnpg/api/v1"
	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
)

func TestRewindExcludesConfigChange(t *testing.T) {
	b := New(nil, "", "pod")
	b.changing = true
	if _, err := b.BeginRewind(); !errors.Is(err, errTransition) {
		t.Fatalf("rewind during configuration change: %v", err)
	}
}

func TestRewindDrainsBeforeRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := New(nil, "", "pod")
		end, err := b.BeginRewind()
		if err != nil {
			t.Fatal(err)
		}
		get, code := b.Acquire(true)
		if code != walrpc.OK || !get.rewind {
			t.Fatal("expected rewind get")
		}
		go end()
		synctest.Wait()
		if _, code := b.Acquire(true); code != walrpc.NotReady {
			t.Errorf("get during release: %s", code)
		}
		if _, err := b.BeginRewind(); !errors.Is(err, errTransition) {
			t.Errorf("second rewind during release: %v", err)
		}
		if _, err := b.Apply(t.Context(), &apiv1.Cluster{}, ""); !errors.Is(err, errTransition) {
			t.Errorf("configuration change during release: %v", err)
		}
		get.Release()
		synctest.Wait()
		finish, err := b.BeginRewind()
		if err != nil {
			t.Fatal(err)
		}
		end() // A stale release must not revoke the new lease.
		if _, err := b.BeginRewind(); !errors.Is(err, errTransition) {
			t.Fatal("second release revoked a newer lease")
		}
		finish()
	})
}
