// SPDX-License-Identifier: Apache-2.0

package walbroker

import (
	"context"
	"crypto/rand"

	"github.com/cloudnative-pg/machinery/pkg/log"
	"golang.org/x/sys/unix"
)

// Fetch into a new directory on the destination filesystem. Never let a
// failed fetch truncate a destination left by an earlier restore.
func (op *Operation) restoreFile(ctx context.Context, dir directory, name, dest string) error {
	if err := dir.canReplace(dest); err != nil {
		return err
	}
	tmp := ".restore-" + rand.Text()
	if err := unix.Mkdirat(dir.fd, tmp, 0o700); err != nil {
		return err
	}
	defer func() {
		if err := unix.Unlinkat(dir.fd, tmp, unix.AT_REMOVEDIR); err != nil {
			log.FromContext(ctx).Error(err, "Removing WAL staging directory")
		}
	}()
	stage, err := dir.child(tmp)
	if err != nil {
		return err
	}
	defer stage.Close()
	defer func() {
		if err := stage.cleanup(); err != nil {
			log.FromContext(ctx).Error(err, "Cleaning WAL staging directory")
		}
	}()
	runner := op.broker.runner
	if op.source != nil {
		runner = op.source.runner
	}
	if err := runner.ArchiveGet(ctx, op.applied.stanza, name, stage.path+"/"+name); err != nil {
		return err
	}
	if _, err := stage.regular(name); err != nil {
		return err
	}
	if err := op.checkRoot(dir); err != nil {
		return err
	}
	if err := dir.canReplace(dest); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return unix.Renameat(stage.fd, name, dir.fd, dest)
}

// Refuse to report success if the configured root moved during the fetch.
func (op *Operation) checkRoot(dir directory) error {
	current, err := openWAL(op.broker.data, op.applied.separate)
	if err != nil {
		return err
	}
	defer current.Close()
	var before, after unix.Stat_t
	if err := unix.Fstat(dir.fd, &before); err != nil {
		return err
	}
	if err := unix.Fstat(current.fd, &after); err != nil {
		return err
	}
	if before.Dev != after.Dev || before.Ino != after.Ino {
		return errLayout
	}
	return nil
}
