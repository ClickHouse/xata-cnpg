// SPDX-License-Identifier: Apache-2.0

package restore

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRestoreWaitsForListener(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	job := restoreRunnable{ready: make(chan struct{})}
	if err := job.Start(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
