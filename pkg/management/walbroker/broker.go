// SPDX-License-Identifier: Apache-2.0

// Package walbroker owns the instance manager's pgBackRest WAL operations.
package walbroker

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/cloudnative-pg/machinery/pkg/log"

	apiv1 "github.com/xataio/xata-cnpg/api/v1"
	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
	"github.com/xataio/xata-cnpg/pkg/pgbackrest"
)

type identity struct {
	uid        string
	generation int64
	stanza     string
	separate   bool
}

func configuration(c *apiv1.Cluster) identity {
	return identity{string(c.UID), c.Generation, c.GetPgBackRestStanzaName(), c.Spec.WalStorage != nil}
}

// Broker admits one foreground operation per direction. Closing idle wakes
// the owner of a transition only after both handlers have written replies.
type Broker struct {
	restoreOnly                 bool
	source                      *source
	runner                      *pgbackrest.Runner
	data, pod                   string
	mu                          sync.Mutex
	applied                     identity
	changing, upgrading, rewind bool
	push, get                   bool
	idle                        chan struct{}
	rewindGet                   chan struct{}
	rewindClosing               bool
}

// BeginRewind permits absolute segment destinations only while pg_rewind
// owns the lease. Wait for an admitted get before returning to startup.
func (b *Broker) BeginRewind() (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.restoreOnly || b.upgrading || b.changing || b.rewind {
		return nil, errTransition
	}
	b.rewind = true
	return sync.OnceFunc(func() {
		b.mu.Lock()
		b.rewindClosing = true
		done := b.rewindGet
		b.mu.Unlock()
		if done != nil {
			<-done
		}
		b.mu.Lock()
		b.rewind = false
		b.rewindClosing = false
		b.mu.Unlock()
	}), nil
}

// New constructs a broker with no applied configuration.
func New(runner *pgbackrest.Runner, data, pod string) *Broker {
	return &Broker{runner: runner, data: data, pod: pod}
}

// Runner returns the manager runner for non-WAL work.
func (b *Broker) Runner() *pgbackrest.Runner {
	if b == nil {
		return nil
	}
	return b.runner
}

// Disable invalidates the last repository when the backend changes.
func (b *Broker) Disable() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.applied = identity{}
}

var errTransition = errors.New("WAL manager transition in progress")

// Apply publishes WAL readiness independently of backup stanza creation.
func (b *Broker) Apply(ctx context.Context, c *apiv1.Cluster, content string) (bool, error) {
	return b.apply(ctx, configuration(c), func(drain func() error) (bool, error) {
		return pgbackrest.WriteConfigAfter(content, b.data, drain)
	})
}

func (b *Broker) apply(ctx context.Context, next identity, write func(func() error) (bool, error)) (bool, error) {
	b.mu.Lock()
	if b.restoreOnly || b.changing || b.upgrading || b.rewind {
		b.mu.Unlock()
		return false, errTransition
	}
	b.changing = true
	b.mu.Unlock()
	var applied identity
	defer func() {
		b.mu.Lock()
		b.applied = applied
		b.changing = false
		b.mu.Unlock()
	}()

	changed, err := write(func() error {
		b.mu.Lock()
		b.applied = identity{}
		idle := b.idle
		b.mu.Unlock()
		return wait(ctx, idle)
	})
	if err == nil {
		applied = next
	}
	return changed, err
}

func wait(ctx context.Context, idle <-chan struct{}) error {
	if idle == nil {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-idle:
		return ctx.Err()
	}
}

// DrainForUpgrade closes admission before replacement. Call the returned
// function only if replacement fails before manager cancellation.
func (b *Broker) DrainForUpgrade(ctx context.Context) (func(), error) {
	b.mu.Lock()
	if b.upgrading || b.changing || b.rewind {
		b.mu.Unlock()
		return nil, errTransition
	}
	b.upgrading = true
	idle := b.idle
	b.mu.Unlock()
	reopen := func() { b.mu.Lock(); b.upgrading = false; b.mu.Unlock() }
	if err := wait(ctx, idle); err != nil {
		reopen()
		return nil, err
	}
	return reopen, nil
}

// Operation holds a slot until the HTTP response or direct drain completes.
type Operation struct {
	source          *source
	broker          *Broker
	restore, rewind bool
	applied         identity
}

// Acquire reserves a slot without queueing.
func (b *Broker) Acquire(restore bool) (*Operation, walrpc.Code) {
	if b == nil {
		return nil, walrpc.NotReady
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.upgrading {
		return nil, walrpc.Upgrading
	}
	if restore && b.rewindClosing {
		return nil, walrpc.NotReady
	}
	if b.restoreOnly && (!restore || b.source == nil) {
		return nil, walrpc.NotReady
	}
	if b.changing && b.applied.stanza == "" {
		return nil, walrpc.NotReady
	}
	if (restore && b.get) || (!restore && b.push) {
		return nil, walrpc.Busy
	}
	if b.idle == nil {
		b.idle = make(chan struct{})
	}
	if restore {
		b.get = true
		if b.rewind {
			b.rewindGet = make(chan struct{})
		}
	} else {
		b.push = true
	}
	return &Operation{broker: b, restore: restore, applied: b.applied, rewind: b.rewind, source: b.source}, walrpc.OK
}

// Release returns the slot after cleanup.
func (op *Operation) Release() {
	b := op.broker
	b.mu.Lock()
	defer b.mu.Unlock()
	if op.restore {
		b.get = false
		if b.rewindGet != nil {
			close(b.rewindGet)
			b.rewindGet = nil
		}
	} else {
		b.push = false
	}
	if !b.get && !b.push {
		close(b.idle)
		b.idle = nil
	}
}

// DrainPush is restricted to former-primary startup. Machinery supplies an
// absolute path, unlike the PostgreSQL archive command.
func (b *Broker) DrainPush(ctx context.Context, c *apiv1.Cluster, path string) error {
	name, ok := strings.CutPrefix(path, b.data+"/pg_wal/")
	if !ok {
		return errors.New("unexpected WAL drain path")
	}
	op, code := b.Acquire(false)
	if op != nil {
		defer op.Release()
		ctx, cancel := context.WithTimeout(ctx, walrpc.Budget)
		defer cancel()
		code = op.run(ctx, c, walrpc.RestoreRequest{WALName: name}, true)
	}
	if code != walrpc.OK {
		return errors.New("WAL drain: " + string(code))
	}
	return nil
}

// Run validates the request against the current cluster and applied configuration.
func (op *Operation) Run(ctx context.Context, c *apiv1.Cluster, req walrpc.RestoreRequest) walrpc.Code {
	if op.source != nil {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		stop := context.AfterFunc(op.source.ctx, cancel)
		defer stop()
		if op.source.ctx.Err() != nil {
			return walrpc.NotReady
		}
		return op.run(ctx, nil, req, false)
	}
	return op.run(ctx, c, req, false)
}

func (op *Operation) checkCluster(c *apiv1.Cluster, drain bool) (walrpc.Code, bool) {
	if op.source != nil {
		return walrpc.OK, true
	}
	pod := op.broker.pod
	if c == nil || pod == "" {
		return walrpc.NotReady, false
	}
	if c.Spec.Backup == nil || !c.Spec.Backup.IsPgBackRestConfigured() {
		return walrpc.WrongBackend, false
	}
	switch {
	case op.restore && c.IsReplica() && pod == c.Status.CurrentPrimary:
		return walrpc.WrongBackend, false
	case op.restore && c.IsPgBackRestSuspended():
		return walrpc.NotFound, false
	case !op.restore && c.GetEnabledWALArchivePluginName() != "":
		return walrpc.WrongBackend, false
	case !op.restore && !drain && pod != c.Status.CurrentPrimary:
		if c.IsReplica() && pod != c.Status.TargetPrimary {
			return walrpc.OK, false
		}
		return walrpc.NotPrimary, false
	case c.IsPgBackRestSuspended():
		return walrpc.OK, false
	}
	if op.applied.stanza == "" || op.applied != configuration(c) {
		return walrpc.NotReady, false
	}
	return walrpc.OK, true
}

func (op *Operation) run(ctx context.Context, c *apiv1.Cluster, req walrpc.RestoreRequest, drain bool) walrpc.Code {
	if !walrpc.ValidName(req.WALName, op.restore) {
		return walrpc.Invalid
	}
	dest := ""
	if op.restore {
		dest = op.destination(req)
		if dest == "" {
			return walrpc.Invalid
		}
	}
	if code, execute := op.checkCluster(c, drain); !execute {
		return code
	}
	dir, err := openWAL(op.broker.data, op.applied.separate)
	if err != nil {
		return walrpc.Internal
	}
	defer dir.Close()
	if op.restore {
		err = op.restoreFile(ctx, dir, req.WALName, dest)
	} else {
		err = op.archive(ctx, dir, req.WALName)
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return walrpc.Timeout
	case ctx.Err() != nil:
		return walrpc.Internal
	case err == nil:
		return walrpc.OK
	case errors.Is(err, pgbackrest.ErrWALNotFound):
		return walrpc.NotFound
	default:
		var cmd *pgbackrest.CommandError
		if errors.As(err, &cmd) {
			log.FromContext(ctx).Warning("WAL command failed", "command", cmd.Command, "exit", cmd.ExitCode)
		} else {
			log.FromContext(ctx).Warning("WAL file operation failed", "name", req.WALName)
		}
		return walrpc.Internal
	}
}
