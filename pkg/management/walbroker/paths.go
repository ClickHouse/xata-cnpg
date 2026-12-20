// SPDX-License-Identifier: Apache-2.0

package walbroker

import (
	"errors"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
)

const volume = "/var/lib/postgresql/wal/pg_wal"

func (op *Operation) destination(req walrpc.RestoreRequest) string {
	name, path := req.WALName, req.DestinationPath
	if strings.HasSuffix(name, ".history") {
		if path == "pg_wal/RECOVERYHISTORY" {
			return "RECOVERYHISTORY"
		}
		return ""
	}
	if path == "pg_wal/RECOVERYXLOG" {
		return "RECOVERYXLOG"
	}
	if op.rewind && len(name) == 24 && (path == op.broker.data+"/pg_wal/"+name ||
		(op.applied.separate && path == volume+"/"+name)) {
		return name
	}
	return ""
}

// Keep directory descriptors for all manager-side operations. pgBackRest
// itself reopens paths by name and may scan siblings for async push.
type directory struct {
	fd   int
	path string
}

const directoryFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

var errLayout = errors.New("unexpected WAL file layout")

func (d directory) Close() { _ = unix.Close(d.fd) }

func (d directory) child(name string) (directory, error) {
	fd, err := unix.Openat(d.fd, name, directoryFlags, 0)
	return directory{fd, d.path + "/" + name}, err
}

func openDirectory(path string) (directory, error) {
	relative, ok := strings.CutPrefix(path, "/")
	if !ok {
		return directory{}, errLayout
	}
	fd, err := unix.Open("/", directoryFlags, 0)
	if err != nil {
		return directory{}, err
	}
	d := directory{fd: fd}
	for part := range strings.SplitSeq(relative, "/") {
		if part == "" || part == "." || part == ".." {
			d.Close()
			return directory{}, errLayout
		}
		next, err := d.child(part)
		d.Close()
		if err != nil {
			return directory{}, err
		}
		d = next
	}
	return d, nil
}

func openWAL(data string, separate bool) (directory, error) {
	root, err := openDirectory(data)
	if err != nil {
		return directory{}, err
	}
	defer root.Close()
	if !separate {
		return root.child("pg_wal")
	}
	buf := make([]byte, len(volume)+1)
	n, err := unix.Readlinkat(root.fd, "pg_wal", buf)
	if err != nil || string(buf[:n]) != volume {
		return directory{}, errLayout
	}
	return openDirectory(volume)
}

func (d directory) regular(name string) (int64, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(d.fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return 0, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		return 0, errLayout
	}
	return stat.Size, nil
}

func (d directory) canReplace(name string) error {
	_, err := d.regular(name)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}
