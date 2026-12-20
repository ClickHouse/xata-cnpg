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

package hardening_test

import (
	"os"
	"os/exec"
	"testing"

	"github.com/xataio/xata-cnpg/internal/cmd/manager/instance/hardenexec"
	"github.com/xataio/xata-cnpg/pkg/management/hardening"
)

// WrapCommand re-executes this binary. Dispatch the real launcher command.
func TestMain(m *testing.M) {
	if len(os.Args) >= 3 && os.Args[1] == "instance" && os.Args[2] == "harden-exec" {
		cmd := hardenexec.NewCmd()
		cmd.SetArgs(os.Args[3:])
		if err := cmd.Execute(); err != nil {
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

func TestExecPreservesEnv(t *testing.T) {
	cmd := exec.Command("/usr/bin/printenv", "LD_LIBRARY_PATH", "PG_OOM_ADJUST_VALUE")
	cmd.Env = []string{"LD_LIBRARY_PATH=/opt/pg/lib", "PG_OOM_ADJUST_VALUE=0"}
	// An empty name routes through the launcher with no restrictions.
	hardening.WrapCommand(cmd, hardening.Features{""})
	if cmd.Path != "/proc/self/exe" {
		t.Fatalf("command was not wrapped: %q", cmd.Path)
	}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "/opt/pg/lib\n0\n" {
		t.Fatalf("printenv: %v, output %q", err, out)
	}
}
