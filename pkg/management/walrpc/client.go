// SPDX-License-Identifier: Apache-2.0

package walrpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/xataio/xata-cnpg/pkg/management/url"
)

// Client sends WAL metadata only to the local manager.
type Client struct{ http *http.Client }

// NewClient disables proxies, redirects and connection reuse. A lost reply
// may mean that the operation already completed, so never replay a POST.
func NewClient() *Client {
	return &Client{http: &http.Client{
		Transport: &http.Transport{
			DialContext:       (&net.Dialer{Timeout: time.Second}).DialContext,
			DisableKeepAlives: true, DisableCompression: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Archive accepts PostgreSQL archive_command paths.
func (c *Client) Archive(ctx context.Context, path string) error {
	name := strings.TrimPrefix(path, "pg_wal/")
	if !ValidName(name, false) {
		return errMalformed
	}
	return c.call(ctx, url.PathWALArchive, ArchiveRequest{WALName: name})
}

// Restore requests a single file by name.
func (c *Client) Restore(ctx context.Context, name, dest string) error {
	if !ValidName(name, true) || dest == "" {
		return errMalformed
	}
	return c.call(ctx, url.PathWALRestore, RestoreRequest{WALName: name, DestinationPath: dest})
}

func (c *Client) call(ctx context.Context, path string, payload any) error {
	ctx, cancel := context.WithTimeout(ctx, Budget+15*time.Second)
	defer cancel()
	data, err := json.Marshal(payload)
	if err != nil || len(data) > MaxBytes {
		return errMalformed
	}
	until := time.Now().Add(5 * time.Second)
	for delay := 100 * time.Millisecond; ; delay = min(delay*2, time.Second) {
		code, err := c.post(ctx, path, data)
		if err == nil {
			switch code {
			case OK:
				return nil
			case NotFound:
				if path == url.PathWALRestore {
					return ErrWALNotFound
				}
				return errMalformed
			default:
				err = fmt.Errorf("WAL manager: %s", code)
			}
		}
		var op *net.OpError
		dial := errors.As(err, &op) && op.Op == "dial"
		if !dial && code != Busy && code != NotReady && code != Upgrading {
			return err
		}
		if time.Until(until) <= delay {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func (c *Client) post(ctx context.Context, path string, data []byte) (Code, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		url.Build("http", "127.0.0.1", path, url.LocalPort), bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", MediaType)
	resp, err := c.http.Do(req) //nolint:gosec // Fixed loopback instance-manager endpoint.
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var value string
	if resp.Header.Get("Content-Type") != MediaType || decode(resp.Body, map[string]*string{"code": &value}) != nil {
		return "", errMalformed
	}
	code := Code(value)
	if code.Status() == 0 || code.Status() != resp.StatusCode {
		return "", errMalformed
	}
	return code, nil
}
