/*
Copyright © contributors to CloudNativePG, established as
CloudNativePG a Series of LF Projects, LLC.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

SPDX-License-Identifier: Apache-2.0
*/

package hardening

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	// managerPath is the instance manager binary that the Pod, the
	// archive_command and the restore_command execute.
	managerPath = "/controller/manager"

	// managerDir holds the instance manager binary when a Landlock rule
	// covers it. managerPath is then a symbolic link into it.
	managerDir = "/controller/bin"
)

// moveToOwnDir moves file into dir and leaves a symbolic link to the new
// name in its place. It does nothing when file is a symbolic link already.
//
// A Landlock rule on a file does not survive an online upgrade, which
// replaces the binary with a new inode. A rule on /controller would also
// cover the ServiceAccount token. A rule on a directory of its own covers
// every later binary.
func moveToOwnDir(file, dir string) error {
	info, err := os.Lstat(file)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}

	// The old name stays valid at every step, because PostgreSQL can run
	// archive_command at any time. A file at target or link is what an
	// interrupted call left.
	target := filepath.Join(dir, filepath.Base(file))
	link := file + ".link"
	for _, name := range []string{target, link} {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.Link(file, target); err != nil {
		return err
	}
	if err := os.Symlink(target, link); err != nil {
		return err
	}
	return os.Rename(link, file)
}
