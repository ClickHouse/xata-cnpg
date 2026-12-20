// SPDX-License-Identifier: Apache-2.0

package walbroker

import (
	"context"
	"errors"
	"os"

	"github.com/xataio/xata-cnpg/pkg/pgbackrest"
)

type source struct {
	ctx    context.Context
	runner *pgbackrest.Runner
}

// NewRestore constructs a closed, get-only broker for a bootstrap job.
func NewRestore(runner *pgbackrest.Runner, data, wal string) (*Broker, error) {
	if wal != "" && wal != volume {
		return nil, errLayout
	}
	return &Broker{restoreOnly: true, runner: runner, data: data, applied: identity{separate: wal != ""}}, nil
}

// Normal reports whether the broker serves the cluster's own repository.
func (b *Broker) Normal() bool { return b != nil && !b.restoreOnly }

// InstallRecovery checks that the base restore configuration is still in
// place. A job has no reconciler and cannot replace it through Apply.
func (b *Broker) InstallRecovery(
	ctx context.Context, runner *pgbackrest.Runner, stanza, config string,
) (func(), error) {
	content, err := os.ReadFile(pgbackrest.ConfigFilePath)
	if err != nil {
		return nil, err
	}
	if string(content) != config {
		return nil, errors.New("restore repository configuration changed")
	}
	return b.install(ctx, runner, stanza)
}

func (b *Broker) install(ctx context.Context, runner *pgbackrest.Runner, stanza string) (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.restoreOnly || b.source != nil || runner == nil || stanza == "" || b.idle != nil {
		return nil, errTransition
	}
	ctx, cancel := context.WithCancel(ctx)
	b.source = &source{ctx: ctx, runner: runner}
	b.applied.stanza = stanza
	return func() {
		b.mu.Lock()
		b.source = nil
		b.applied.stanza = ""
		idle := b.idle
		b.mu.Unlock()
		cancel()
		if idle != nil {
			<-idle
		}
	}, nil
}
