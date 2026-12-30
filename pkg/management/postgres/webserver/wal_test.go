// SPDX-License-Identifier: Apache-2.0

package webserver

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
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
	"github.com/xataio/xata-cnpg/pkg/utils"
)

func localServer(t *testing.T, instance *postgres.Instance) *Webserver {
	t.Helper()
	c := &apiv1.Cluster{}
	c.Name = "branch"
	c.Namespace = "default"
	c.Status.CurrentPrimary = "pod"
	c.Annotations = map[string]string{utils.PgBackRestSuspended: "enabled"}
	c.Spec.Backup = &apiv1.BackupConfiguration{
		PgBackRest: &apiv1.PgBackRestConfiguration{Repository: &apiv1.PgBackRestRepository{}},
	}
	instance.WithPodName("pod").WithClusterName(c.Name).WithNamespace(c.Namespace)
	cli := fake.NewClientBuilder().WithScheme(scheme.BuildWithAllKnownScheme()).WithObjects(c).Build()
	ws, err := NewLocalWebServer(instance, cli, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

const archiveBody = `{"walName":"000000010000000000000001"}`

func TestWALRequests(t *testing.T) {
	instance := postgres.NewInstance()
	instance.WAL = walbroker.New(nil, "/pgdata", "pod")
	ws := localServer(t, instance)
	for _, tt := range []struct {
		method, query, body, media string
		want                       walrpc.Code
	}{
		{http.MethodGet, "", "", "", walrpc.Method},
		{http.MethodPost, "?x=1", archiveBody, walrpc.MediaType, walrpc.Invalid},
		{http.MethodPost, "", archiveBody, "text/plain", walrpc.Unsupported},
		{http.MethodPost, "", strings.Repeat(" ", 1025), walrpc.MediaType, walrpc.TooLarge},
		{http.MethodPost, "", `{"walName":"bad"}`, walrpc.MediaType, walrpc.Invalid},
		{http.MethodPost, "", archiveBody, walrpc.MediaType, walrpc.OK},
	} {
		req := httptest.NewRequest(tt.method, url.PathWALArchive+tt.query, strings.NewReader(tt.body))
		req.ContentLength = -1
		req.Header.Set("Content-Type", tt.media)
		w := httptest.NewRecorder()
		ws.server.Handler.ServeHTTP(w, req)
		if w.Code != tt.want.Status() || w.Body.String() != fmt.Sprintf("{\"code\":%q}\n", tt.want) {
			t.Errorf("want %s got %d %s", tt.want, w.Code, w.Body.String())
		}
		if tt.want == walrpc.Method && w.Header().Get("Allow") != http.MethodPost {
			t.Error("missing Allow")
		}
	}
}

type blockedReply struct {
	*httptest.ResponseRecorder
	writing, release chan struct{}
}

func (w *blockedReply) Write(data []byte) (int, error) {
	close(w.writing)
	<-w.release
	return w.ResponseRecorder.Write(data)
}

func TestUpgradeWaitsForResponse(t *testing.T) {
	instance := postgres.NewInstance()
	instance.WAL = walbroker.New(nil, "/pgdata", "pod")
	ws := localServer(t, instance)
	post := func(w http.ResponseWriter) {
		req := httptest.NewRequest(http.MethodPost, url.PathWALArchive, strings.NewReader(archiveBody))
		req.Header.Set("Content-Type", walrpc.MediaType)
		ws.server.Handler.ServeHTTP(w, req)
	}
	w := &blockedReply{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	go post(w)
	select {
	case <-w.writing:
	case <-time.After(2 * time.Second):
		t.Fatal("no response")
	}
	done := make(chan error, 1)
	go func() { _, err := instance.WAL.DrainForUpgrade(t.Context()); done <- err }()
	until := time.After(time.Second)
	for {
		next := httptest.NewRecorder()
		post(next)
		if next.Code == http.StatusServiceUnavailable && strings.Contains(next.Body.String(), "upgrading") {
			break
		}
		select {
		case <-until:
			t.Fatal("admission still open")
		case <-time.After(time.Millisecond):
		}
	}
	select {
	case err := <-done:
		t.Fatalf("upgrade did not drain response: %v", err)
	default:
	}
	close(w.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestListenerReadiness(t *testing.T) {
	ws := localServer(t, postgres.NewInstance())
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	ws.server.Addr = listener.Addr().String()
	if err := ws.Start(t.Context()); err == nil {
		t.Fatal("bound occupied address")
	}
	select {
	case <-ws.Ready():
		t.Fatal("reported a failed bind as ready")
	default:
	}
	replacement := localServer(t, postgres.NewInstance())
	replacement.server.Addr = "127.0.0.1:0"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- replacement.Start(ctx) }()
	select {
	case <-replacement.Ready():
	case <-time.After(time.Second):
		t.Fatal("listener did not bind")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
