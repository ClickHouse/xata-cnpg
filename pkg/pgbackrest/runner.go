// SPDX-License-Identifier: Apache-2.0

package pgbackrest

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	apiv1 "github.com/xataio/xata-cnpg/api/v1"
)

// DefaultExecutable avoids PATH lookup even for manager-owned commands.
const DefaultExecutable = "/usr/bin/pgbackrest"

// Runner owns an immutable snapshot of the manager's startup environment.
type Runner struct {
	executable string
	env        []string
}

// NewRunner captures the environment before any requests arrive.
func NewRunner(executable string, env []string) (*Runner, error) {
	if !filepath.IsAbs(executable) {
		return nil, errors.New("pgbackrest requires an absolute executable path")
	}
	return &Runner{executable: executable, env: append([]string{}, env...)}, nil
}

// ForRecovery selects the source role for both base restore and replay.
func (r *Runner) ForRecovery(repo *apiv1.PgBackRestRepository) (*Runner, error) {
	role, err := RepositoryRoleARN(repo)
	if err != nil {
		return nil, err
	}
	clone := &Runner{executable: r.executable}
	for _, v := range r.env {
		if role == "" || !strings.HasPrefix(v, "AWS_ROLE_ARN=") {
			clone.env = append(clone.env, v)
		}
	}
	if role != "" {
		clone.env = append(clone.env, "AWS_ROLE_ARN="+role)
	}
	return clone, nil
}

func (r *Runner) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, r.executable, args...) // #nosec G204 -- absolute executable set at startup.
	cmd.Env = append([]string{}, r.env...)
	cmd.WaitDelay = 2 * time.Second
	return cmd
}
