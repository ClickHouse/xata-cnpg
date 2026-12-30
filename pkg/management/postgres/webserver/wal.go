// SPDX-License-Identifier: Apache-2.0

package webserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/xataio/xata-cnpg/pkg/management/url"
	"github.com/xataio/xata-cnpg/pkg/management/walrpc"
)

func readWAL(w http.ResponseWriter, r *http.Request, restore bool) (walrpc.RestoreRequest, walrpc.Code) {
	var empty walrpc.RestoreRequest
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		return empty, walrpc.Method
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.Header.Get("Cookie") != "" {
		return empty, walrpc.Invalid
	}
	if len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != walrpc.MediaType {
		return empty, walrpc.Unsupported
	}
	if r.ContentLength > walrpc.MaxBytes {
		return empty, walrpc.TooLarge
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(2 * time.Second))
	defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	req, err := walrpc.DecodeRequest(http.MaxBytesReader(w, r.Body, walrpc.MaxBytes), restore)
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		return empty, walrpc.TooLarge
	}
	if err != nil {
		return empty, walrpc.Invalid
	}
	return req, walrpc.OK
}

func (ws *localWebserverEndpoints) wal(w http.ResponseWriter, r *http.Request) {
	controller := http.NewResponseController(w)
	_ = controller.SetWriteDeadline(time.Now().Add(walrpc.Budget + 5*time.Second))
	reply := func(code walrpc.Code) {
		w.Header().Set("Content-Type", walrpc.MediaType)
		w.WriteHeader(code.Status())
		_ = json.NewEncoder(w).Encode(walrpc.Response{Code: code})
		_ = controller.Flush()
	}
	restore := r.URL.Path == url.PathWALRestore
	req, code := readWAL(w, r, restore)
	if code != walrpc.OK {
		reply(code)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), walrpc.Budget)
	defer cancel()
	op, code := ws.instance.WAL.Acquire(restore)
	if op == nil {
		reply(code)
		return
	}
	defer op.Release()
	if !ws.instance.WAL.Normal() {
		reply(op.Run(ctx, nil, req))
		return
	}
	cluster, err := ws.getCluster(ctx)
	if err != nil {
		reply(walrpc.Internal)
		return
	}
	reply(op.Run(ctx, cluster, req))
}
