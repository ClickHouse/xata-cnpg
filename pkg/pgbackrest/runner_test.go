// SPDX-License-Identifier: Apache-2.0

package pgbackrest

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	apiv1 "github.com/xataio/xata-cnpg/api/v1"
)

func TestRunnerSnapshot(t *testing.T) {
	dir := t.TempDir()
	binary := dir + "/pgbackrest"
	// Record the actual environment, including the number of role entries,
	// once per command. The fixture only receives synthetic values.
	script := `#!/bin/sh
set -eu
op=${3:-$2}
file="$CAPTURE/$op"
printf '%s\n' "$@" > "$file"
/usr/bin/env >> "$file"
echo '[{}]'
`
	// #nosec G306 -- test executable.
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"CAPTURE=" + dir, "AWS_ROLE_ARN=old", "AWS_ROLE_ARN=pod", "WALG_FUTURE=trusted",
		"AWS_WEB_IDENTITY_TOKEN_FILE=/projected/web", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE=/projected/pod",
		"PGBACKREST_REPO1_GCS_KEY=/projected/gcs", "HTTPS_PROXY=proxy", "SSL_CERT_FILE=/ca",
	}
	runner, err := NewRunner(binary, env)
	if err != nil {
		t.Fatal(err)
	}
	trusted := append([]string{}, env[3:]...)
	env[3] = "WALG_FUTURE=mutated"
	for _, key := range []string{"PATH", "AWS_ROLE_ARN", "WALG_FUTURE", "PGBACKREST_REPO1_GCS_KEY", "CALLER_ONLY"} {
		t.Setenv(key, "untrusted")
	}
	if !runner.IsAvailable() {
		t.Fatal("absolute executable unavailable")
	}
	source, err := runner.ForRecovery(&apiv1.PgBackRestRepository{S3: &apiv1.PgBackRestS3{RoleARN: testRoleARN}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	commands := map[string]func() error{
		"archive-push":  func() error { return runner.ArchivePush(ctx, "pod", "wal") },
		"archive-get":   func() error { return source.ArchiveGet(ctx, "src", "wal", "dest") },
		"stanza-create": func() error { return runner.StanzaCreate(ctx, "pod") },
		"backup":        func() error { return runner.Backup(ctx, "pod", "full", "") },
		"restore":       func() error { return source.Restore(ctx, "src", "/pgdata", "label") },
		"info":          func() error { _, err := runner.Info(ctx, "pod"); return err },
		"server":        func() error { return runner.serverCommand().Run() },
	}
	var wg sync.WaitGroup
	for name, run := range commands {
		wg.Go(func() {
			if err := run(); err != nil {
				t.Errorf("%s: %v", name, err)
				return
			}
			data, err := os.ReadFile(dir + "/" + name) //nolint:gosec // Fixed fixture names.
			if err != nil {
				t.Error(err)
				return
			}
			output := string(data)
			role := "pod"
			if name == "restore" || name == "archive-get" {
				role = testRoleARN
			}
			if !strings.HasPrefix(output, "--config="+ConfigFilePath+"\n") || strings.Contains(output, "untrusted") ||
				strings.Contains(output, "mutated") || strings.Count(output, "AWS_ROLE_ARN=") != 1 ||
				!strings.Contains(output, "AWS_ROLE_ARN="+role+"\n") {
				t.Errorf("%s: wrong configuration or role", name)
			}
			for _, entry := range trusted {
				if !strings.Contains(output, entry+"\n") {
					t.Errorf("%s: missing %s", name, entry)
				}
			}
		})
	}
	wg.Wait()
}

func TestEmptyRunnerEnvironment(t *testing.T) {
	if _, err := NewRunner("pgbackrest", nil); err == nil {
		t.Fatal("accepted relative executable")
	}
	t.Setenv("CALLER_ONLY", "untrusted")
	r, err := NewRunner("/usr/bin/env", nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.command(context.Background()).Output()
	if err != nil || len(out) != 0 {
		t.Fatalf("empty environment: %d bytes, %v", len(out), err)
	}
}
