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

// Package hardening applies optional Linux restrictions to the instance
// manager and the PostgreSQL process tree.
package hardening

import (
	"fmt"
	"os/exec"
	"slices"
	"strings"
)

// Feature names a kernel restriction or audit mode.
type Feature string

const (
	// NoDumpable clears the instance manager's dumpable flag to restrict
	// ptrace and procfs access by other processes with the same UID.
	NoDumpable Feature = "no-dumpable"

	// MDWE prevents writable mappings from becoming executable. It requires
	// Linux 6.3 or later and disables the PostgreSQL LLVM JIT.
	MDWE Feature = "mdwe"

	// SeccompLog requests audit records instead of denying matching calls.
	SeccompLog Feature = "seccomp-log"

	// Seccomp adds a system call deny-list on top of the runtime's profile.
	Seccomp Feature = "seccomp"
)

// Use a fixed order so equivalent configurations produce the same Pod spec.
var features = [...]Feature{
	NoDumpable,
	MDWE,
	SeccompLog,
	Seccomp,
}

// All returns every supported feature in application order.
func All() Features {
	return slices.Clone(features[:])
}

// subtree reports whether harden-exec applies the feature to the PostgreSQL
// process tree. The other features restrict the instance manager itself.
func (f Feature) subtree() bool {
	return f != NoDumpable
}

// Features lists distinct features in application order.
type Features []Feature

// Parse expands a single preset or reads a comma-separated feature list.
// Lists ignore empty fields and duplicates. A preset cannot be a list item.
func Parse(s string) (Features, error) {
	switch strings.TrimSpace(s) {
	case "", "off":
		return nil, nil
	case "audit":
		return Features{NoDumpable, SeccompLog}, nil
	case "baseline":
		return Features{NoDumpable, Seccomp}, nil
	case "strict":
		return Features{NoDumpable, MDWE, Seccomp}, nil
	}

	var set Features
	for name := range strings.SplitSeq(s, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !slices.Contains(features[:], Feature(name)) {
			return nil, fmt.Errorf("unknown hardening feature %q", name)
		}
		if !set.Has(Feature(name)) {
			set = append(set, Feature(name))
		}
	}
	if set.Has(Seccomp) && set.Has(SeccompLog) {
		return nil, fmt.Errorf("hardening features %q and %q exclude each other", Seccomp, SeccompLog)
	}

	var result Features
	for _, f := range features {
		if set.Has(f) {
			result = append(result, f)
		}
	}
	return result, nil
}

// Has reports whether the set contains f.
func (fs Features) Has(f Feature) bool {
	return slices.Contains(fs, f)
}

// String returns the comma-separated list that [Parse] reads.
func (fs Features) String() string {
	names := make([]string, len(fs))
	for i, f := range fs {
		names[i] = string(f)
	}
	return strings.Join(names, ",")
}

// Subtree returns the features that harden-exec applies.
func (fs Features) Subtree() Features {
	var result Features
	for _, f := range fs {
		if f.subtree() {
			result = append(result, f)
		}
	}
	return result
}

// PostgresOptions disables JIT compilation when [MDWE] prevents LLVM from
// making generated code executable. An unavailable provider keeps queries
// above jit_above_cost from failing, even if a session enables JIT.
func (fs Features) PostgresOptions() []string {
	if fs.Has(MDWE) {
		return []string{"-c", "jit_provider=disabled_by_mdwe"}
	}
	return nil
}

// selfExe is the running instance manager. The link stays valid after an
// online upgrade replaces the file on disk.
const selfExe = "/proc/self/exe"

// WrapCommand routes cmd through harden-exec and returns the features for
// the PostgreSQL process tree. It leaves cmd alone if no setup is needed.
// Go has no hook between fork and exec, so the launcher applies restrictions
// in the child before it replaces itself with PostgreSQL.
//
// With [NoDumpable], the manager cannot write /proc/self/coredump_filter.
// The launcher writes it instead so PostgreSQL inherits the requested filter.
func WrapCommand(cmd *exec.Cmd, fs Features, coredumpFilter string) Features {
	if !fs.Has(NoDumpable) {
		coredumpFilter = ""
	}
	sub := fs.Subtree()
	if len(sub) == 0 && coredumpFilter == "" {
		return nil
	}
	args := []string{selfExe, "instance", "harden-exec", "--features", sub.String()}
	if coredumpFilter != "" {
		args = append(args, "--coredump-filter", coredumpFilter)
	}
	// A PATH lookup can make cmd.Path differ from argv[0]. Preserve both.
	args = append(args, "--", cmd.Path)
	args = append(args, cmd.Args...)
	cmd.Path = selfExe
	cmd.Args = args
	return sub
}
