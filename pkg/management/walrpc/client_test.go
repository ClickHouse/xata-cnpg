// SPDX-License-Identifier: Apache-2.0

package walrpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

const testSegment = "00000001000000000000002A"

func TestStrictRequest(t *testing.T) {
	for _, body := range []string{
		`{}`, `null`, `{"walName":null}`, `{"walName":123}`, `{"walName":""}`,
		`{"walName":"a","walName":"b"}`, `{"WalName":"a"}`, `{"walName":"a","env":{}}`,
		`{"walName":"a"} false`, `{"walName":"a"`, `{"walName":"a"}` + strings.Repeat(" ", MaxBytes),
	} {
		if _, err := DecodeRequest(strings.NewReader(body), false); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestStrictReply(t *testing.T) {
	for _, tt := range []struct {
		status int
		body   string
	}{
		{200, ""},
		{200, `{"code":""}`},
		{200, `{"Code":"ok"}`},
		{200, `{"code":"ok","code":"ok"}`},
		{200, `{"code":"ok"} {}`},
		{200, `{"code":"ok"}` + strings.Repeat(" ", MaxBytes)},
		{404, "old manager"},
		{404, `{"code":"ok"}`},
		{200, `{"code":"wal_not_found"}`},
		{302, `{"code":"ok"}`},
	} {
		c := NewClient()
		c.http.Transport = transport(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: tt.status,
				Header:     http.Header{"Content-Type": {MediaType}},
				Body:       io.NopCloser(strings.NewReader(tt.body)),
			}, nil
		})
		err := c.Restore(context.Background(), testSegment, "pg_wal/RECOVERYXLOG")
		if !errors.Is(err, errMalformed) {
			t.Errorf("reply %v: %v", tt, err)
		}
	}
}

func TestLostReply(t *testing.T) {
	c := NewClient()
	calls := 0
	c.http.Transport = transport(func(*http.Request) (*http.Response, error) { calls++; return nil, io.ErrUnexpectedEOF })
	if err := c.Archive(context.Background(), "pg_wal/"+testSegment); err == nil || calls != 1 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestAdmissionRetries(t *testing.T) {
	for _, first := range []Code{Busy, NotReady, Upgrading, "dial"} {
		c := NewClient()
		calls := 0
		c.http.Transport = transport(func(req *http.Request) (*http.Response, error) {
			calls++
			body, err := io.ReadAll(req.Body)
			if err != nil || string(body) != `{"walName":"`+testSegment+`"}` {
				t.Fatalf("request: %q %v", body, err)
			}
			if req.URL.Host != "127.0.0.1:8010" || req.Method != http.MethodPost {
				t.Fatal(req.URL)
			}
			code := OK
			if calls == 1 {
				code = first
			}
			if code == "dial" {
				return nil, &net.OpError{Op: "dial", Err: io.EOF}
			}
			return &http.Response{
				StatusCode: code.Status(), Header: http.Header{"Content-Type": {MediaType}},
				Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"code":%q}`, code))),
			}, nil
		})
		if err := c.Archive(t.Context(), testSegment); err != nil || calls != 2 {
			t.Fatalf("%s: calls=%d err=%v", first, calls, err)
		}
	}
}

func TestRestoreReplies(t *testing.T) {
	for code, httpStatus := range status {
		if code == Busy || code == NotReady || code == Upgrading {
			continue
		}
		c := NewClient()
		c.http.Transport = transport(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: httpStatus, Header: http.Header{"Content-Type": {MediaType}},
				Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"code":%q}`, code))),
			}, nil
		})
		err := c.Restore(t.Context(), testSegment, "pg_wal/RECOVERYXLOG")
		if (err == nil) != (code == OK) || errors.Is(err, ErrWALNotFound) != (code == NotFound) {
			t.Errorf("%s: %v", code, err)
		}
	}
}
