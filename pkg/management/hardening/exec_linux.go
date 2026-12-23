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
	"fmt"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// Exec replaces the launcher with path only after all restrictions succeed.
// The caller must supply argv[0], which can differ from path.
func Exec(features Features, coredumpFilter, path string, argv []string) error {
	if len(argv) == 0 {
		return errors.New("missing argument list")
	}

	// execve keeps only the calling thread. Pin it so thread-local filters
	// survive execve. On failure, never return a partially restricted thread
	// to the Go scheduler.
	runtime.LockOSThread()

	// The filter survives execve.
	if coredumpFilter != "" {
		//nolint:gosec // the kernel owns the file
		if err := os.WriteFile("/proc/self/coredump_filter", []byte(coredumpFilter), 0o600); err != nil {
			return err
		}
	}

	for _, f := range features {
		if err := apply(f); err != nil {
			return fmt.Errorf("applying hardening feature %q: %w", f, err)
		}
	}

	return unix.Exec(path, argv, os.Environ())
}

func apply(f Feature) error {
	switch f {
	case MDWE:
		return applyMDWE()
	case SeccompLog:
		return applySeccomp(true)
	case Seccomp:
		return applySeccomp(false)
	default:
		return errors.New("feature does not apply to the PostgreSQL process tree")
	}
}
