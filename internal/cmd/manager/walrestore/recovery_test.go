// SPDX-License-Identifier: Apache-2.0

package walrestore

import (
	"context"
	"errors"
	"testing"

	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
)

func TestFatalReplay(t *testing.T) {
	for _, name := range []string{"../invalid", "000000010000000000000001"} {
		cmd := NewCmd()
		cmd.SetArgs([]string{"--pgbackrest-recovery", name, "pg_wal/RECOVERYXLOG"})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := cmd.ExecuteContext(ctx); !errors.Is(err, walrpc.ErrFatalRecovery) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
