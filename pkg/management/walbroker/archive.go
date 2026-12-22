// SPDX-License-Identifier: Apache-2.0

package walbroker

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/xataio/xata-cnpg/pkg/pgbackrest"
)

var emptyBackupHistoryFileRe = regexp.MustCompile(`size of WAL segment '([0-9A-F]{24}\.[0-9A-F]{8}\.backup)' is 0`)

func (op *Operation) archive(ctx context.Context, dir directory, name string) error {
	return op.pushWithRepair(ctx, dir, func() error {
		size, err := dir.regular(name)
		if err != nil {
			return err
		}
		if size == 0 && strings.HasSuffix(name, ".backup") {
			return nil
		}
		return op.broker.runner.ArchivePush(ctx, op.applied.stanza, op.broker.data+"/pg_wal/"+name)
	})
}

func (op *Operation) pushWithRepair(ctx context.Context, dir directory, push func() error) error {
	err := push()
	if err == nil || ctx.Err() != nil {
		return err
	}
	if pgbackrest.IsStanzaMissingFromRepo(err) {
		if createErr := op.broker.runner.StanzaCreate(ctx, op.applied.stanza); createErr != nil {
			return errors.Join(err, createErr)
		}
		return push()
	}
	// pgBackRest 2.59 can block the queue on an empty history file (issue 2856).
	var cmd *pgbackrest.CommandError
	if !errors.As(err, &cmd) {
		return err
	}
	match := emptyBackupHistoryFileRe.FindStringSubmatch(cmd.Stderr)
	if match == nil {
		return err
	}
	if markErr := dir.markEmptyDone(match[1]); markErr != nil {
		return errors.Join(err, markErr)
	}
	return push()
}

func (d directory) markEmptyDone(name string) error {
	status, err := d.child("archive_status")
	if err != nil {
		return err
	}
	defer status.Close()
	if _, err := status.regular(name + ".ready"); err != nil {
		return err
	}
	if err := status.canReplace(name + ".done"); err != nil {
		return err
	}
	if size, err := d.regular(name); err != nil || size != 0 {
		return errLayout
	}
	return unix.Renameat(status.fd, name+".ready", status.fd, name+".done")
}
