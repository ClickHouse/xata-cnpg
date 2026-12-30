// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
)

func TestWALExitCodes(t *testing.T) {
	for err, want := range map[error]int{walrpc.ErrFatalRecovery: 126, walrpc.ErrWALNotFound: 2, errors.New("other"): 1} {
		if got := exitCode(fmt.Errorf("wrapped: %w", err)); got != want {
			t.Errorf("%v: got %d want %d", err, got, want)
		}
	}
}
