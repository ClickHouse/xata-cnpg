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
	"runtime"
	"unsafe"

	seccomp "github.com/elastic/go-seccomp-bpf"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"
)

// Some runtime profiles allow these calls. PostgreSQL and its helpers do
// not normally need them. Reject io_method=io_uring before pod creation
// because that setting requires the io_uring calls below.
var deniedSyscalls = []string{
	// Code without a file on disk.
	"memfd_create", "memfd_secret", "execveat",
	// Access to the memory or the descriptors of another process.
	"ptrace", "process_vm_readv", "process_vm_writev", "process_madvise",
	"pidfd_getfd", "kcmp",
	// Kernel attack surface.
	"io_uring_setup", "io_uring_enter", "io_uring_register",
	"userfaultfd", "perf_event_open", "bpf",
	"add_key", "request_key", "keyctl",
	"unshare", "setns", "mount", "umount2", "pivot_root", "chroot",
	"open_tree", "move_mount", "fsopen", "fsconfig", "fsmount", "fspick", "mount_setattr", "open_tree_attr",
	"open_by_handle_at", "name_to_handle_at", "personality",
}

// shmExec is SHM_EXEC from linux/shm.h. x/sys/unix does not define it.
const shmExec = 0o100000

var allowedSocketFamilies = []uint64{
	unix.AF_UNIX, unix.AF_INET, unix.AF_INET6, unix.AF_NETLINK,
}

func socketRule(conditions ...seccomp.Condition) seccomp.NameWithConditions {
	return seccomp.NameWithConditions{Name: "socket", Conditions: conditions}
}

// The kernel takes the most restrictive result across all filters, so this
// policy cannot relax the container runtime profile.
func seccompPolicy(action seccomp.Action) seccomp.Policy {
	// The kernel reads 32-bit socket arguments, but seccomp compares 64 bits.
	// The family checks reject nonzero upper bits. Check the protocol separately
	// so the equality test for Multipath TCP sees the same value as the kernel.
	const maxInt32Arg = 1<<32 - 1

	// Match the error that MDWE returns for denied mappings.
	memAction := action
	if action == seccomp.ActionErrno {
		memAction |= seccomp.Action(unix.EACCES)
	}

	otherFamily := make([]seccomp.Condition, len(allowedSocketFamilies))
	for i, family := range allowedSocketFamilies {
		otherFamily[i] = seccomp.Condition{Argument: 0, Operation: seccomp.NotEqual, Value: family}
	}

	return seccomp.Policy{
		DefaultAction: seccomp.ActionAllow,
		Syscalls: []seccomp.SyscallGroup{
			{Names: deniedSyscalls, Action: action},
			{
				Action: action,
				NamesWithCondtions: []seccomp.NameWithConditions{
					socketRule(otherFamily...),
					socketRule(seccomp.Condition{Argument: 2, Operation: seccomp.GreaterThan, Value: maxInt32Arg}),
					// PostgreSQL does not need Multipath TCP.
					socketRule(seccomp.Condition{Argument: 2, Operation: seccomp.Equal, Value: unix.IPPROTO_MPTCP}),
					// glibc needs NETLINK_ROUTE only.
					socketRule(
						seccomp.Condition{Argument: 0, Operation: seccomp.Equal, Value: unix.AF_NETLINK},
						seccomp.Condition{Argument: 2, Operation: seccomp.NotEqual, Value: unix.NETLINK_ROUTE},
					),
					// Only local socket pairs are needed.
					{Name: "socketpair", Conditions: seccomp.ArgumentConditions{
						{Argument: 0, Operation: seccomp.NotEqual, Value: unix.AF_UNIX},
					}},
				},
			},
			// MDWE checks each mapping separately. A writable alias can change
			// the contents of an executable mapping. An old size of zero tells
			// mremap to duplicate a shared mapping. System V shared memory uses
			// shmat rather than mmap.
			{
				Action: memAction,
				NamesWithCondtions: []seccomp.NameWithConditions{{
					Name: "shmat",
					Conditions: seccomp.ArgumentConditions{
						{Argument: 2, Operation: seccomp.BitsSet, Value: shmExec},
					},
				}, {
					Name: "mmap",
					Conditions: seccomp.ArgumentConditions{
						{Argument: 2, Operation: seccomp.BitsSet, Value: unix.PROT_EXEC},
						{Argument: 3, Operation: seccomp.BitsSet, Value: unix.MAP_ANONYMOUS},
						// MAP_SHARED and MAP_SHARED_VALIDATE, not MAP_PRIVATE.
						{Argument: 3, Operation: seccomp.BitsSet, Value: unix.MAP_SHARED},
					},
				}, {
					Name: "mremap",
					Conditions: seccomp.ArgumentConditions{
						{Argument: 1, Operation: seccomp.Equal, Value: 0},
					},
				}},
			},
		},
	}
}

// nativeArch returns the audit architecture for the native syscall ABI.
func nativeArch() (uint32, error) {
	switch runtime.GOARCH {
	case "amd64":
		return unix.AUDIT_ARCH_X86_64, nil
	case "arm64":
		return unix.AUDIT_ARCH_AARCH64, nil
	default:
		return 0, fmt.Errorf("no seccomp filter for the architecture %s", runtime.GOARCH)
	}
}

// System call numbers depend on the ABI. go-seccomp-bpf uses the default
// action (allow) on an architecture mismatch, so check the ABI separately.
// The library rejects x32 calls with ENOSYS even in log mode.
func archFilter(arch uint32, action seccomp.Action) []bpf.Instruction {
	const archOffset = 4 // offsetof(struct seccomp_data, arch)
	if action == seccomp.ActionErrno {
		action |= seccomp.Action(unix.ENOSYS)
	}
	return []bpf.Instruction{
		bpf.LoadAbsolute{Off: archOffset, Size: 4},
		bpf.JumpIf{Cond: bpf.JumpEqual, Val: arch, SkipTrue: 1},
		bpf.RetConstant{Val: uint32(action)},
		bpf.RetConstant{Val: uint32(seccomp.ActionAllow)},
	}
}

// loadFilter installs a filter for the calling thread.
func loadFilter(instructions []bpf.Instruction) error {
	raw, err := bpf.Assemble(instructions)
	if err != nil {
		return err
	}
	filter := make([]unix.SockFilter, len(raw))
	for i, r := range raw {
		filter[i] = unix.SockFilter{Code: r.Op, Jt: r.Jt, Jf: r.Jf, K: r.K}
	}
	//nolint:gosec // bpf.Assemble limits the length
	program := unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	//nolint:gosec // the system call takes a pointer to the program
	_, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_LOG,
		uintptr(unsafe.Pointer(&program)))
	if errno != 0 {
		return fmt.Errorf("seccomp(SECCOMP_SET_MODE_FILTER): %w", errno)
	}
	return nil
}

// Only the calling thread survives execve, so the filters need no TSYNC.
func applySeccomp(logOnly bool) error {
	if !seccomp.Supported() {
		return errors.New("the kernel does not support seccomp filters")
	}
	action := seccomp.ActionErrno
	if logOnly {
		action = seccomp.ActionLog
	}

	arch, err := nativeArch()
	if err != nil {
		return err
	}
	// Without CAP_SYS_ADMIN the kernel loads a filter only with no_new_privs.
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", err)
	}
	if err := loadFilter(archFilter(arch, action)); err != nil {
		return err
	}
	return seccomp.LoadFilter(seccomp.Filter{
		// Without the flag the kernel does not audit an errno result.
		Flag:   seccomp.FilterFlagLog,
		Policy: seccompPolicy(action),
	})
}
