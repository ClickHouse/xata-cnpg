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
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
)

func TestCoversServiceAccount(t *testing.T) {
	tests := []struct {
		dir  string
		want bool
	}{
		{"/", true},
		{"/run", true},
		{"/run/", true},
		{"/var/run", true},
		{"/run/secrets", true},
		{"/var/run/secrets/kubernetes.io", true},
		{"/run/secrets/kubernetes.io/serviceaccount", true},
		{"/var/run/secrets/kubernetes.io/serviceaccount/..data", true},
		{"/run/secrets/eks.amazonaws.com/serviceaccount", false},
		{"/var/run/secrets/azure/tokens", false},
		{"/runner", false},
		{"/controller/run", false},
		{"/projected", false},
	}
	for _, tt := range tests {
		if got := coversServiceAccount(tt.dir); got != tt.want {
			t.Errorf("coversServiceAccount(%q) = %v, want %v", tt.dir, got, tt.want)
		}
	}
}

func TestLandlockRulesDoNotCoverTheToken(t *testing.T) {
	// The scratch volume is mounted at all three.
	scratchMounts := []string{"/run", "/tmp", "/controller"}

	for _, dir := range slices.Concat(readOnlyDirs, writableDirs, writableFileDirs) {
		if coversServiceAccount(dir) || slices.Contains(scratchMounts, dir) {
			t.Errorf("a rule on %q exposes the ServiceAccount token", dir)
		}
	}
}

func TestTokenDirs(t *testing.T) {
	t.Setenv("AWS_WEB_IDENTITY_TOKEN_FILE", "/var/run/secrets/eks.amazonaws.com/serviceaccount/token")
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "")
	dirs, err := tokenDirs()
	if err != nil {
		t.Fatal(err)
	}
	// /var/run can be a link to /run on the machine that runs the test.
	if len(dirs) != 1 || coversServiceAccount(dirs[0]) {
		t.Errorf("tokenDirs() = %v", dirs)
	}

	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "/var/run/secrets/kubernetes.io/serviceaccount/token")
	if _, err := tokenDirs(); err == nil {
		t.Error("tokenDirs() accepted the directory of the ServiceAccount token")
	}
}

// podLayoutEnv enables the tests that create the directories of an instance
// Pod at their real paths. Set it only in a disposable machine.
const podLayoutEnv = "HARDENING_TEST_POD_LAYOUT"

const (
	dataDir     = "/var/lib/postgresql"
	tokenFile   = serviceAccountDir + "/token"
	managerCopy = managerDir + "/manager"
	// dataProgram is a program that the process tree could have written.
	dataProgram = dataDir + "/hardening-test-program"
)

// landlockProbes are the checks of the Landlock features.
var landlockProbes = map[string]func() string{
	"read_token":        func() string { return readResult(tokenFile) },
	"read_manager":      func() string { return readResult(managerCopy) },
	"write_tmp":         func() string { return createResult("/tmp") },
	"write_scratch":     func() string { return createResult(scratch) },
	"write_manager_dir": func() string { return createResult(managerDir) },
	"write_data":        func() string { return createResult(dataDir) },
	"exec_image":        func() string { return errName(exec.Command("/usr/bin/true").Run()) },
	"exec_data":         func() string { return errName(exec.Command(dataProgram).Run()) },
	"bind_any":          func() string { return tcpResult(unix.Bind, 0) },
	"connect_closed":    func() string { return tcpResult(unix.Connect, 1) },
	"connect_listed": func() string {
		port, err := strconv.Atoi(os.Getenv(TCPConnectEnvVar))
		if err != nil {
			return "unset"
		}
		return tcpResult(unix.Connect, port)
	},
	"signal_parent": func() string { return errName(unix.Kill(os.Getppid(), 0)) },
	"abstract_parent": func() string {
		fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		if err != nil {
			return errName(err)
		}
		defer func() { _ = unix.Close(fd) }()
		return errName(unix.Connect(fd, &unix.SockaddrUnix{Name: abstractSocket(os.Getppid())}))
	},
	"proc_self_mem": func() string {
		f, err := os.OpenFile("/proc/self/mem", os.O_RDWR, 0)
		if err == nil {
			_ = f.Close()
		}
		return errName(err)
	},
	"ioctl_dev_null": func() string {
		f, err := os.Open("/dev/null")
		if err != nil {
			return errName(err)
		}
		defer func() { _ = f.Close() }()
		_, err = unix.IoctlGetTermios(int(f.Fd()), unix.TCGETS) //nolint:gosec // a file descriptor
		return errName(err)
	},
}

func readResult(path string) string {
	_, err := os.ReadFile(path) //nolint:gosec // a fixed path
	return errName(err)
}

// createResult creates a file in dir and returns the result.
func createResult(dir string) string {
	f, err := os.CreateTemp(dir, "hardening-probe-*")
	if err == nil {
		_ = f.Close()
		_ = os.Remove(f.Name()) //nolint:gosec // the file it created
	}
	return errName(err)
}

// tcpResult calls bind or connect on a TCP socket with a loopback address
// and port, and returns the result.
func tcpResult(call func(int, unix.Sockaddr) error, port int) string {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
	if err != nil {
		return errName(err)
	}
	defer func() { _ = unix.Close(fd) }()
	return errName(call(fd, &unix.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}))
}

// abstractSocket returns the name of the abstract UNIX socket of the test
// process with pid.
func abstractSocket(pid int) string {
	return "@hardening-test-" + strconv.Itoa(pid)
}

// skipWithoutLandlock skips the test when the kernel does not have Landlock
// ABI abi or later.
func skipWithoutLandlock(t *testing.T, abi int) {
	t.Helper()
	if got, err := llsys.LandlockGetABIVersion(); err != nil || got < abi {
		t.Skipf("the test needs Landlock ABI %d, the kernel has %d (%v)", abi, got, err)
	}
}

// setUpPodLayout creates what the Landlock rules expect of an instance Pod,
// a ServiceAccount token, and a copy of the test binary in managerDir for
// Exec to run. It writes to the root filesystem, so the test runs only when
// podLayoutEnv is set.
func setUpPodLayout(t *testing.T) {
	t.Helper()
	if os.Getenv(podLayoutEnv) == "" {
		t.Skipf("%s is not set", podLayoutEnv)
	}
	for _, dir := range []string{managerDir, serviceAccountDir, dataDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(tokenFile, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copyExecutable(t, self, managerCopy)
	t.Setenv(helperProgramEnv, managerCopy)
}

// copyExecutable copies the program src to dst. It replaces dst with a
// rename, because a write fails with ETXTBSY while the kernel still holds
// dst for a probe process of an earlier test.
func copyExecutable(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src) //nolint:gosec // a program of the test
	if err != nil {
		t.Fatal(err)
	}
	tmp := dst + ".new"
	if err := os.WriteFile(tmp, data, 0o700); err != nil { //nolint:gosec // an executable
		t.Fatal(err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		t.Fatal(err)
	}
}

func TestExecLandlock(t *testing.T) {
	skipWithoutLandlock(t, 2)
	setUpPodLayout(t)

	expect(t, runHelper(t, nil, ""), map[string]string{
		"read_token": "ok", "write_tmp": "ok", "write_scratch": "ok", "proc_self_mem": "ok",
	})
	expect(t, runHelper(t, Features{Landlock}, ""), map[string]string{
		"no_new_privs":      "1",
		"read_token":        "EACCES",
		"read_manager":      "ok",
		"write_tmp":         "EACCES",
		"write_scratch":     "EACCES",
		"write_manager_dir": "EACCES",
		"write_data":        "ok",
		"proc_self_mem":     "EACCES",
		"ioctl_dev_null":    "ENOTTY",
	})
}

// Without its own directory for the binary, the feature fails and the
// program does not start.
func TestExecLandlockWithoutManagerDir(t *testing.T) {
	skipWithoutLandlock(t, 2)
	if _, err := os.Stat(managerDir); err == nil {
		t.Skipf("%s exists", managerDir)
	}
	results := startHelper(t, helperEnv+"=exec", helperFeaturesEnv+"="+Features{Landlock}.String())
	if !strings.Contains(results["exec"], "not in its own directory") {
		t.Errorf("exec=%q", results["exec"])
	}
}

func TestExecLandlockExec(t *testing.T) {
	skipWithoutLandlock(t, 1)
	setUpPodLayout(t)
	copyExecutable(t, "/usr/bin/true", dataProgram)

	expect(t, runHelper(t, nil, ""), map[string]string{"exec_image": "ok", "exec_data": "ok"})
	expect(t, runHelper(t, Features{LandlockExec}, ""), map[string]string{
		"no_new_privs": "1",
		"exec_image":   "ok",
		"exec_data":    "EACCES",
	})
}

func TestTCPConnectPorts(t *testing.T) {
	ports, err := tcpConnectPorts(" 5432, 443,,8010,")
	if err != nil {
		t.Fatal(err)
	}
	if want := []uint16{5432, 443, 8010}; !slices.Equal(ports, want) {
		t.Errorf("got %v, want %v", ports, want)
	}
	for _, list := range []string{"http", "70000", "-1"} {
		if _, err := tcpConnectPorts(list); err == nil {
			t.Errorf("tcpConnectPorts(%q) returned no error", list)
		}
	}
}

func TestExecLandlockNet(t *testing.T) {
	skipWithoutLandlock(t, 4)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)

	expect(t, runHelper(t, Features{LandlockNet}, ""), map[string]string{
		"bind_any":       "EACCES",
		"connect_closed": "ECONNREFUSED",
	})
	t.Setenv(TCPConnectEnvVar, port)
	expect(t, runHelper(t, nil, ""), map[string]string{
		"bind_any":       "ok",
		"connect_closed": "ECONNREFUSED",
		"connect_listed": "ok",
	})
	expect(t, runHelper(t, Features{LandlockNet}, ""), map[string]string{
		"bind_any":       "EACCES",
		"connect_closed": "EACCES",
		"connect_listed": "ok",
	})
}

// The probe process is a child of the test process, which is outside the
// Landlock domain.
func TestExecLandlockScope(t *testing.T) {
	skipWithoutLandlock(t, 6)
	listener, err := net.Listen("unix", abstractSocket(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()

	expect(t, runHelper(t, nil, ""), map[string]string{"signal_parent": "ok", "abstract_parent": "ok"})
	expect(t, runHelper(t, Features{LandlockScope}, ""), map[string]string{
		"no_new_privs":    "1",
		"signal_parent":   "EPERM",
		"abstract_parent": "EPERM",
	})
}
