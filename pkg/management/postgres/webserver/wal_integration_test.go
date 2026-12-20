// SPDX-License-Identifier: Apache-2.0

package webserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	apiv1 "github.com/xataio/xata-cnpg/api/v1"
	"github.com/xataio/xata-cnpg/internal/scheme"
	"github.com/xataio/xata-cnpg/pkg/management/postgres"
	"github.com/xataio/xata-cnpg/pkg/management/url"
	"github.com/xataio/xata-cnpg/pkg/management/walbroker"
	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
	"github.com/xataio/xata-cnpg/pkg/pgbackrest"
)

// This test requires an isolated container. It exercises the production port,
// config path and managed symlink. Never reuse an existing repository or WAL root.
func TestWALManagerReplacement(t *testing.T) {
	if os.Getenv("CNPG_WAL_INTEGRATION") != "1" {
		t.Skip("requires a disposable instance filesystem")
	}
	const (
		volume = "/var/lib/postgresql/wal/pg_wal"
		name   = "000000010000000000000001"
		role   = "arn:aws:iam::123456789012:role/source"
	)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{filepath.Dir(pgbackrest.ConfigFilePath), volume} {
		check(os.Mkdir(dir, 0o700))
		t.Cleanup(func() { check(os.RemoveAll(dir)) })
	}
	data := t.TempDir()
	check(os.Symlink(volume, data+"/pg_wal"))
	script := `#!/bin/sh
set -eu
printf '%s %s %s\n' "$AWS_ROLE_ARN" "$2" "$3" >> "$CALLS"
if [ "$3" = archive-get ]; then
    case "$4" in *.history) exit 1;; esac
    echo "$AWS_ROLE_ARN" > "$5"
fi
`
	binary := data + "/pgbackrest"
	// #nosec G306 -- executable test fixture.
	check(os.WriteFile(binary, []byte(script), 0o700))
	runner, err := pgbackrest.NewRunner(binary, []string{"AWS_ROLE_ARN=pod", "CALLS=" + data + "/calls"})
	check(err)
	t.Setenv("AWS_ROLE_ARN", "caller")
	c := &apiv1.Cluster{}
	c.Name = "branch"
	c.Namespace = "default"
	c.Status.CurrentPrimary = "pod"
	c.Spec.WalStorage = &apiv1.StorageConfiguration{}
	c.Spec.Backup = &apiv1.BackupConfiguration{
		PgBackRest: &apiv1.PgBackRestConfiguration{Repository: &apiv1.PgBackRestRepository{}},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	client := walrpc.NewClient()
	job, err := walbroker.NewRestore(runner, data, volume)
	check(err)
	stop := startInstance(ctx, t, job, c)
	source, err := runner.ForRecovery(&apiv1.PgBackRestRepository{S3: &apiv1.PgBackRestS3{RoleARN: role}})
	check(err)
	_, err = pgbackrest.WriteConfigFile("[source]", data)
	check(err)
	check(source.Restore(ctx, "source", data, "label"))
	end, err := job.InstallRecovery(ctx, source, "source", "[source]")
	check(err)
	check(client.Restore(ctx, name, "pg_wal/RECOVERYXLOG"))
	if err := client.Restore(ctx, "00000002.history", "pg_wal/RECOVERYHISTORY"); !errors.Is(err, walrpc.ErrWALNotFound) {
		t.Fatalf("missing history: %v", err)
	}
	end()
	stop()
	check(os.Rename(volume+"/RECOVERYXLOG", volume+"/"+name))
	normal := walbroker.New(runner, data, "pod")
	stop = startInstance(ctx, t, normal, c)
	_, err = normal.Apply(ctx, c, "[branch]")
	check(err)
	check(client.Archive(ctx, "pg_wal/"+name))
	_, err = normal.DrainForUpgrade(ctx)
	check(err)
	stop()

	// The replacement starts without applied state even though the file exists.
	replacement := walbroker.New(runner, data, "pod")
	stop = startInstance(ctx, t, replacement, c)
	defer stop()
	changed, err := replacement.Apply(ctx, c, "[branch]")
	check(err)
	if changed {
		t.Fatal("replacement rewrote unchanged configuration")
	}
	release, err := replacement.BeginRewind()
	check(err)
	check(client.Restore(ctx, name, volume+"/"+name))
	release()
	calls, err := os.ReadFile(data + "/calls") //nolint:gosec // Test-owned fixture output.
	check(err)
	want := []string{
		role + " --stanza=source restore", role + " --stanza=source archive-get",
		role + " --stanza=source archive-get", "pod --stanza=branch archive-push", "pod --stanza=branch archive-get",
	}
	if string(calls) != strings.Join(want, "\n")+"\n" {
		t.Fatalf("unexpected calls: %s", calls)
	}
}

func TestFencedPartialArchive(t *testing.T) {
	if os.Getenv("CNPG_WAL_INTEGRATION") != "1" {
		t.Skip("requires a disposable instance filesystem")
	}
	const segment = "000000010000000000000001"
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	configDir := filepath.Dir(pgbackrest.ConfigFilePath)
	check(os.Mkdir(configDir, 0o700))
	t.Cleanup(func() { check(os.RemoveAll(configDir)) })
	data, err := filepath.EvalSymlinks(t.TempDir())
	check(err)
	check(os.Mkdir(data+"/pg_wal", 0o700))
	path := data + "/pg_wal/" + segment
	check(os.WriteFile(path, []byte("checkpoint"), 0o600))
	control := "#!/bin/sh\necho \"Latest checkpoint's REDO WAL file: " + segment + "\"\n"
	// #nosec G306 -- executable pg_controldata fixture.
	check(os.WriteFile(data+"/pg_controldata", []byte(control), 0o700))
	t.Setenv("PATH", data)
	script := `#!/bin/sh
set -eu
test "$3" = archive-push
test "$4" = "$SEGMENT.partial"
test "$4" -ef "$SEGMENT"
echo archived >> "$SEGMENT.calls"
if [ -f "$SEGMENT.fail" ]; then exit 1; fi
`
	// #nosec G306 -- executable pgBackRest fixture.
	check(os.WriteFile(data+"/pgbackrest", []byte(script), 0o700))
	runner, err := pgbackrest.NewRunner(data+"/pgbackrest", []string{"SEGMENT=" + path})
	check(err)
	c := &apiv1.Cluster{}
	c.Name = "branch"
	c.Namespace = "default"
	c.Status.CurrentPrimary = "pod"
	c.Status.TargetPrimary = "pod"
	c.Spec.Backup = &apiv1.BackupConfiguration{
		PgBackRest: &apiv1.PgBackRestConfiguration{Repository: &apiv1.PgBackRestRepository{}},
	}
	instance := postgres.NewInstance().WithNamespace(c.Namespace).WithClusterName(c.Name).WithPodName("pod")
	instance.SetFencing(true)
	instance.PgData = data
	instance.WAL = walbroker.New(runner, data, "pod")
	_, err = instance.WAL.Apply(t.Context(), c, "[branch]")
	check(err)
	ws := remoteWebserverEndpoints{
		instance:    instance,
		typedClient: fake.NewClientBuilder().WithScheme(scheme.BuildWithAllKnownScheme()).WithObjects(c).Build(),
	}
	for _, want := range []int{http.StatusOK, http.StatusBadRequest} {
		if want == http.StatusBadRequest {
			check(os.WriteFile(path+".fail", nil, 0o600))
		}
		w := httptest.NewRecorder()
		ws.pgArchivePartial(w, httptest.NewRequest(http.MethodPost, url.PathPgArchivePartial, nil))
		if w.Code != want {
			t.Fatalf("expected %d, got %d: %s", want, w.Code, w.Body.String())
		}
		if _, err := os.Lstat(path + ".partial"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("partial link after %d: %v", want, err)
		}
		_, err := os.Stat(path)
		check(err)
	}
	calls, err := os.ReadFile(path + ".calls") //nolint:gosec // Test-owned command log.
	check(err)
	if string(calls) != "archived\narchived\n" {
		t.Fatalf("unexpected calls: %s", calls)
	}
}

func startInstance(ctx context.Context, t *testing.T, b *walbroker.Broker, c *apiv1.Cluster) func() {
	t.Helper()
	instance := postgres.NewInstance().WithNamespace(c.Namespace).WithClusterName(c.Name).WithPodName("pod")
	instance.WAL = b
	cli := fake.NewClientBuilder().WithScheme(scheme.BuildWithAllKnownScheme()).WithObjects(c).Build()
	ws, err := NewLocalWebServer(instance, cli, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- ws.Start(ctx) }()
	select {
	case err := <-done:
		cancel()
		t.Fatalf("bind: %v", err)
	case <-ws.Ready():
	case <-ctx.Done():
		cancel()
		t.Fatal(ctx.Err())
	}
	return func() {
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
