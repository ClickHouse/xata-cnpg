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

package archiver

import (
	"context"
	"errors"

	"k8s.io/utils/ptr"

	apiv1 "github.com/xataio/xata-cnpg/api/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("pgBackRest dispatch", func() {
	It("checks the primary before it delegates a push", func() {
		cluster := &apiv1.Cluster{}
		cluster.Status.CurrentPrimary = "current"
		cluster.Spec.Plugins = []apiv1.PluginConfiguration{{Name: "legacy", Enabled: ptr.To(false)}}
		cluster.Spec.Backup = &apiv1.BackupConfiguration{
			PgBackRest: &apiv1.PgBackRestConfiguration{Repository: &apiv1.PgBackRestRepository{}},
		}
		sentinel := errors.New("push failed")
		calls := 0
		push := func(_ context.Context, c *apiv1.Cluster, name string) error {
			calls++
			Expect(c).To(BeIdenticalTo(cluster))
			Expect(name).To(Equal("pg_wal/segment"))
			return sentinel
		}
		err := Run(context.Background(), "target", "/ignored", cluster, "pg_wal/segment", push)
		Expect(err).To(MatchError(errSwitchoverInProgress))
		Expect(calls).To(BeZero())
		Expect(Run(context.Background(), "current", "/ignored", cluster, "pg_wal/segment", push)).To(MatchError(sentinel))
		Expect(calls).To(Equal(1))
	})
})
