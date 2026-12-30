// SPDX-License-Identifier: Apache-2.0

package walbroker

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sys/unix"

	apiv1 "github.com/xataio/xata-cnpg/api/v1"
	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
)

// ArchivePartial is only for the fenced primary's checkpoint segment. Keep
// ownership of the push slot until the manager-created link is removed.
func (b *Broker) ArchivePartial(ctx context.Context, cluster *apiv1.Cluster, name string) error {
	if len(name) != 24 || !walrpc.ValidName(name, false) {
		return errLayout
	}
	op, code := b.Acquire(false)
	if op == nil {
		return fmt.Errorf("partial WAL archive: %s", code)
	}
	defer op.Release()
	if cluster.Status.CurrentPrimary != b.pod || cluster.Status.TargetPrimary != b.pod {
		return errors.New("partial WAL archive requires the current and target primary")
	}
	if code, execute := op.checkCluster(cluster, false); !execute {
		if code == walrpc.OK {
			return nil // Suspended.
		}
		return fmt.Errorf("partial WAL archive: %s", code)
	}
	ctx, cancel := context.WithTimeout(ctx, walrpc.Budget)
	defer cancel()
	dir, err := openWAL(b.data, op.applied.separate)
	if err != nil {
		return err
	}
	defer dir.Close()
	return op.linkAndPush(ctx, dir, name)
}

func (op *Operation) linkAndPush(ctx context.Context, dir directory, name string) (result error) {
	var original unix.Stat_t
	if err := unix.Fstatat(dir.fd, name, &original, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if original.Mode&unix.S_IFMT != unix.S_IFREG || original.Nlink != 1 {
		return errLayout
	}
	partial := name + ".partial"
	if err := unix.Linkat(dir.fd, name, dir.fd, partial, 0); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, unix.Unlinkat(dir.fd, partial, 0)) }()
	return op.pushWithRepair(ctx, dir, func() error {
		if err := op.checkRoot(dir); err != nil {
			return err
		}
		for _, leaf := range []string{name, partial} {
			var stat unix.Stat_t
			if err := unix.Fstatat(dir.fd, leaf, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return err
			}
			if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 2 ||
				stat.Dev != original.Dev || stat.Ino != original.Ino {
				return errLayout
			}
		}
		return op.broker.runner.ArchivePush(ctx, op.applied.stanza, op.broker.data+"/pg_wal/"+partial)
	})
}
