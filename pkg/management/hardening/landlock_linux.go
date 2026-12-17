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
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/landlock-lsm/go-landlock/landlock"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"

	"github.com/xataio/xata-cnpg/pkg/postgres"
)

const (
	accessRead = landlock.AccessFSSet(llsys.AccessFSReadFile | llsys.AccessFSReadDir)

	// accessWriteFile changes files that exist.
	accessWriteFile = landlock.AccessFSSet(llsys.AccessFSWriteFile | llsys.AccessFSTruncate)

	// accessWrite creates, changes, renames and removes files.
	accessWrite = accessWriteFile | landlock.AccessFSSet(
		llsys.AccessFSRemoveDir|llsys.AccessFSRemoveFile|llsys.AccessFSMakeDir|
			llsys.AccessFSMakeReg|llsys.AccessFSMakeSock|llsys.AccessFSMakeFifo|
			llsys.AccessFSMakeSym|llsys.AccessFSRefer)

	accessIoctlDev = landlock.AccessFSSet(llsys.AccessFSIoctlDev)

	accessExecute = landlock.AccessFSSet(llsys.AccessFSExecute)

	// handledFS is every filesystem right of Landlock ABI 5 except execute.
	// No rule grants the creation of device nodes.
	handledFS = accessRead | accessWrite | accessIoctlDev |
		landlock.AccessFSSet(llsys.AccessFSMakeChar|llsys.AccessFSMakeBlock)

	scratch = postgres.ScratchDataDirectory

	// serviceAccountDir is the ServiceAccount token mount, under /run and
	// not its /var/run alias.
	serviceAccountDir = "/run/secrets/kubernetes.io/serviceaccount"
)

// The scratch volume is mounted at /run, /tmp and /controller, and the
// ServiceAccount token is below /run. A rule covers everything below its
// directory, across mount points, so no rule names one of the three
// directories: each names a subdirectory of the scratch volume.
var (
	// imageDirs holds the programs and libraries of the image.
	imageDirs = []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", "/opt"}

	// readOnlyDirs holds what the process tree reads and never writes.
	// /proc is read-only because a write right would also cover
	// /proc/self/mem.
	readOnlyDirs = slices.Concat(imageDirs, []string{
		"/etc", "/sys", "/proc", "/plugins",
		postgres.ExtensionsBaseDirectory,
		postgres.ProjectedVolumeDirectory,
		scratch + "/certificates",
		scratch + "/pgbackrest",
		scratch + "/external",
		managerDir,
	})

	// writableDirs holds the directories that the process tree owns.
	writableDirs = []string{
		"/var/lib/postgresql",
		"/dev/shm",
		postgres.SocketDirectory,
		postgres.TemporaryDirectory,
		postgres.SpoolDirectory,
		walRestoreSpoolDir,
	}

	// writableFileDirs holds the directories in which the process tree
	// writes to files that exist: device nodes and the log pipes of the
	// instance manager.
	writableFileDirs = []string{"/dev", postgres.LogPath}

	// createdDirs are the directories of the rules that the instance
	// manager can create after PostgreSQL starts. A rule cannot name a
	// missing path.
	createdDirs = []string{
		scratch + "/certificates",
		scratch + "/pgbackrest",
		scratch + "/external",
		postgres.SocketDirectory,
		postgres.TemporaryDirectory,
		postgres.SpoolDirectory,
		walRestoreSpoolDir,
		postgres.LogPath,
	}

	// tokenFileEnvVars name the workload identity token files of the
	// backup tools. GCS gets its credentials from the metadata server.
	tokenFileEnvVars = []string{"AWS_WEB_IDENTITY_TOKEN_FILE", "AZURE_FEDERATED_TOKEN_FILE"}
)

// walRestoreSpoolDir is the spool of the wal-restore command.
const walRestoreSpoolDir = scratch + "/wal-restore-spool"

// coversServiceAccount reports whether a rule on dir gives access to the
// ServiceAccount token.
func coversServiceAccount(dir string) bool {
	dir = filepath.Clean(dir)
	if rest, ok := strings.CutPrefix(dir, "/var/run"); ok && (rest == "" || rest[0] == '/') {
		dir = "/run" + rest
	}
	within := func(path, parent string) bool {
		return path == parent || parent == "/" || strings.HasPrefix(path, parent+"/")
	}
	return within(serviceAccountDir, dir) || within(dir, serviceAccountDir)
}

// tokenDirs returns the directories of the workload identity tokens. It
// refuses a directory that would expose the ServiceAccount token.
func tokenDirs() ([]string, error) {
	var dirs []string
	for _, name := range tokenFileEnvVars {
		file := os.Getenv(name)
		if file == "" {
			continue
		}
		dir := filepath.Dir(file)
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		if coversServiceAccount(dir) {
			return nil, fmt.Errorf("%s is in %s, which also holds the ServiceAccount token", name, dir)
		}
		dirs = append(dirs, dir)
	}
	return dirs, nil
}

// requireLandlockABI returns an error when the kernel does not have
// Landlock ABI minimum or later.
func requireLandlockABI(minimum int) error {
	abi, err := llsys.LandlockGetABIVersion()
	switch {
	case errors.Is(err, unix.EOPNOTSUPP):
		return errors.New("the kernel has Landlock disabled: it is not in the lsm boot parameter")
	case err != nil:
		return fmt.Errorf("the kernel does not support Landlock: %w", err)
	case abi < minimum:
		return fmt.Errorf("the kernel has Landlock ABI %d, the feature needs ABI %d", abi, minimum)
	}
	return nil
}

// requireManagerDir checks that [ProtectManager] moved the instance manager
// binary.
func requireManagerDir() error {
	if _, err := os.Stat(managerDir); err != nil {
		return fmt.Errorf("the instance manager binary is not in its own directory: %w", err)
	}
	return nil
}

// auditDenials makes the kernel audit the denials of the programs that the
// process tree executes, which needs ABI 7. BestEffort drops the rights and
// flags that the kernel does not know. The caller requires the ABI of the
// rights that the feature cannot do without.
func auditDenials(c landlock.Config) landlock.Config {
	return c.EnableLoggingForSubprocesses().BestEffort()
}

// applyLandlock limits filesystem access to the directories above.
func applyLandlock() error {
	// Before ABI 2 the kernel denies every rename across directories.
	if err := requireLandlockABI(2); err != nil {
		return err
	}
	if err := requireManagerDir(); err != nil {
		return err
	}
	for _, dir := range createdDirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	tokens, err := tokenDirs()
	if err != nil {
		return err
	}

	return auditDenials(landlock.Config{HandledAccessFS: handledFS}).RestrictPaths(
		landlock.PathAccess(accessRead, slices.Concat(readOnlyDirs, tokens)...).IgnoreIfMissing(),
		landlock.PathAccess(accessRead|accessWrite, writableDirs...).IgnoreIfMissing(),
		landlock.PathAccess(accessRead|accessWriteFile, writableFileDirs...),
		// A shell checks whether /dev/null is a terminal when it starts.
		landlock.PathAccess(accessIoctlDev, "/dev/null"),
	)
}

// applyLandlockExec limits program execution to the image and the instance
// manager. It does not cover a file mapped as executable.
func applyLandlockExec() error {
	if err := requireLandlockABI(1); err != nil {
		return err
	}
	if err := requireManagerDir(); err != nil {
		return err
	}

	return auditDenials(landlock.Config{HandledAccessFS: accessExecute}).RestrictPaths(
		landlock.PathAccess(accessExecute, imageDirs...).IgnoreIfMissing(),
		landlock.PathAccess(accessExecute, managerDir),
	)
}

// tcpConnectPorts reads the port list of [TCPConnectEnvVar].
func tcpConnectPorts(list string) ([]uint16, error) {
	var ports []uint16
	for field := range strings.SplitSeq(list, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		port, err := strconv.ParseUint(field, 10, 16)
		if err != nil {
			return nil, fmt.Errorf("invalid port in %s: %w", TCPConnectEnvVar, err)
		}
		ports = append(ports, uint16(port))
	}
	return ports, nil
}

// applyLandlockNet limits TCP bind to the PostgreSQL port and, with a port
// list in [TCPConnectEnvVar], TCP connect to the listed ports.
func applyLandlockNet() error {
	if err := requireLandlockABI(4); err != nil {
		return err
	}
	ports, err := tcpConnectPorts(os.Getenv(TCPConnectEnvVar))
	if err != nil {
		return err
	}

	handled := landlock.AccessNetSet(llsys.AccessNetBindTCP)
	rules := []landlock.Rule{landlock.BindTCP(postgres.ServerPort)}
	if len(ports) > 0 {
		handled |= landlock.AccessNetSet(llsys.AccessNetConnectTCP)
		for _, port := range ports {
			rules = append(rules, landlock.ConnectTCP(port))
		}
	}

	return auditDenials(landlock.Config{HandledAccessNet: handled}).RestrictNet(rules...)
}

// applyLandlockScope denies signals and abstract UNIX socket connections to
// processes outside the process tree.
func applyLandlockScope() error {
	if err := requireLandlockABI(6); err != nil {
		return err
	}
	scoped := landlock.ScopedSet(llsys.ScopeSignal | llsys.ScopeAbstractUnixSocket)
	return auditDenials(landlock.Config{Scoped: scoped}).RestrictScoped()
}
