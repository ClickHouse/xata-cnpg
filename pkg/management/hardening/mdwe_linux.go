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
	"fmt"

	"golang.org/x/sys/unix"
)

// MDWE rejects writable executable mappings and attempts to add execute
// permission later. The dynamic loader can still map executable files, but
// LLVM cannot mark generated code executable. See [Features.PostgresOptions].
func applyMDWE() error {
	err := unix.Prctl(unix.PR_SET_MDWE, unix.PR_MDWE_REFUSE_EXEC_GAIN, 0, 0, 0)
	if err != nil {
		// Kernels before Linux 6.3 return EINVAL.
		return fmt.Errorf("prctl(PR_SET_MDWE): %w", err)
	}
	return nil
}
