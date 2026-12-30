// SPDX-License-Identifier: Apache-2.0

package walbroker

import (
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// Bound both descriptor use and total work on unexpected subprocess output.
const (
	maxCleanupDepth   = 8
	maxCleanupEntries = 4096
)

var errCleanupLimit = errors.New("WAL staging cleanup limit exceeded")

func (d directory) cleanup() error {
	// Reopen the pinned directory after the child exits. Some filesystems
	// snapshot the directory listing at open time.
	remaining := maxCleanupEntries
	return d.removeContents(".", maxCleanupDepth, &remaining)
}

func (d directory) removeContents(name string, depth int, remaining *int) (result error) {
	if depth < 0 {
		return errCleanupLimit
	}
	child, err := d.child(name)
	if err != nil {
		return err
	}
	fd := child.fd
	if fd < 0 {
		return unix.EBADF
	}
	file := os.NewFile(uintptr(fd), child.path)
	defer func() { result = errors.Join(result, file.Close()) }()
	for {
		names, err := file.Readdirnames(64)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range names {
			if *remaining == 0 {
				return errCleanupLimit
			}
			*remaining--
			if err := child.removeEntry(entry, depth, remaining); err != nil {
				return err
			}
		}
	}
}

func (d directory) removeEntry(name string, depth int, remaining *int) error {
	var stat unix.Stat_t
	if err := unix.Fstatat(d.fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return unix.Unlinkat(d.fd, name, 0)
	}
	if err := d.removeContents(name, depth-1, remaining); err != nil {
		return err
	}
	return unix.Unlinkat(d.fd, name, unix.AT_REMOVEDIR)
}
