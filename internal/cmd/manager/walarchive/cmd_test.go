// SPDX-License-Identifier: Apache-2.0

package walarchive

import (
	"context"
	"errors"
	"testing"

	"k8s.io/utils/ptr"

	apiv1 "github.com/xataio/xata-cnpg/api/v1"
	"github.com/xataio/xata-cnpg/pkg/management/postgres/archiver"
)

func TestPluginArchiveUsesManagerIdentity(t *testing.T) {
	t.Setenv("POD_NAME", "spoofed")
	cluster := &apiv1.Cluster{}
	cluster.Spec.ReplicaCluster = &apiv1.ReplicaClusterConfiguration{Enabled: ptr.To(true), Source: "upstream"}
	cluster.Status.CurrentPrimary = "primary"
	cluster.Status.TargetPrimary = "primary"
	cluster.Spec.Plugins = []apiv1.PluginConfiguration{{Name: "missing", IsWALArchiver: ptr.To(true)}}
	managerPod := "primary"
	lookup := func() (*apiv1.Cluster, string, error) { return cluster, managerPod, nil }
	var reports []string
	report := func(_ context.Context, message string) error {
		reports = append(reports, message)
		return nil
	}
	// A spoofed replica would skip this deliberately unavailable plugin.
	for _, args := range [][]string{{"wal"}, {"--pod-name=spoofed", "wal"}} {
		cmd := newCmd(lookup, report)
		cmd.SetArgs(args)
		var missing archiver.ErrMissingWALArchiverPlugin
		if err := cmd.ExecuteContext(t.Context()); !errors.As(err, &missing) {
			t.Fatalf("expected plugin dispatch, got %v", err)
		}
	}
	managerPod = ""
	cmd := newCmd(lookup, report)
	cmd.SetArgs([]string{"wal"})
	if err := cmd.ExecuteContext(t.Context()); err == nil {
		t.Fatal("accepted missing manager identity")
	}
	if len(reports) != 2 || reports[0] == "" || reports[1] == "" {
		t.Fatalf("expected two failed archives, got %q", reports)
	}
}
