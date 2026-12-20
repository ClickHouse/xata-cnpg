// SPDX-License-Identifier: Apache-2.0

// Package walrpc defines the local, credential-free WAL protocol.
package walrpc

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"
)

// Shared message limits and operation budget.
const (
	MaxBytes  = 1024
	Budget    = 5 * time.Minute
	MediaType = "application/json"
)

// ArchiveRequest identifies a WAL file under the managed root.
type ArchiveRequest struct {
	WALName string `json:"walName"`
}

// RestoreRequest carries the literal PostgreSQL substitutions.
type RestoreRequest struct {
	WALName         string `json:"walName"`
	DestinationPath string `json:"destinationPath"`
}

// Response contains no command output.
type Response struct {
	Code Code `json:"code"`
}

// Code is the only information returned by the server.
type Code string

// Protocol result codes.
const (
	OK           Code = "ok"
	NotFound     Code = "wal_not_found"
	Invalid      Code = "invalid_argument"
	Method       Code = "method_not_allowed"
	TooLarge     Code = "too_large"
	Unsupported  Code = "unsupported_media_type"
	NotPrimary   Code = "not_primary"
	WrongBackend Code = "wrong_backend"
	Busy         Code = "busy"
	NotReady     Code = "not_ready"
	Upgrading    Code = "upgrading"
	Timeout      Code = "timeout"
	Internal     Code = "internal"
)

var status = map[Code]int{
	OK: http.StatusOK, NotFound: http.StatusNotFound, Invalid: http.StatusBadRequest,
	Method: http.StatusMethodNotAllowed, TooLarge: http.StatusRequestEntityTooLarge,
	Unsupported: http.StatusUnsupportedMediaType, NotPrimary: http.StatusConflict, WrongBackend: http.StatusConflict,
	Busy: http.StatusTooManyRequests, NotReady: http.StatusServiceUnavailable, Upgrading: http.StatusServiceUnavailable,
	Timeout: http.StatusGatewayTimeout, Internal: http.StatusInternalServerError,
}

// Status returns zero for an unknown code.
func (c Code) Status() int { return status[c] }

var (
	// ErrFatalRecovery prevents an uncertain initial replay from ending recovery.
	ErrFatalRecovery = errors.New("initial WAL recovery failed")
	// ErrWALNotFound indicates a confirmed end of archive.
	ErrWALNotFound = errors.New("WAL not found")
	errMalformed   = errors.New("invalid WAL message")
	segment        = regexp.MustCompile(`^[0-9A-F]{24}(\.partial)?$`)
	history        = regexp.MustCompile(`^[0-9A-F]{8}\.history$`)
	backup         = regexp.MustCompile(`^[0-9A-F]{24}\.[0-9A-F]{8}\.backup$`)
)

// ValidName checks the entire input before any path manipulation.
func ValidName(name string, restore bool) bool {
	return segment.MatchString(name) || history.MatchString(name) || (!restore && backup.MatchString(name))
}

// DecodeRequest reads exactly the fields for the selected endpoint.
func DecodeRequest(r io.Reader, restore bool) (RestoreRequest, error) {
	var req RestoreRequest
	fields := map[string]*string{"walName": &req.WALName}
	if restore {
		fields["destinationPath"] = &req.DestinationPath
	}
	err := decode(r, fields)
	return req, err
}

// Consume each expected key once. Struct unmarshalling folds case and
// silently accepts repeated keys. Read to EOF to catch truncated bodies.
func decode(r io.Reader, fields map[string]*string) error {
	data, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return err
	}
	if len(data) > MaxBytes {
		return &http.MaxBytesError{Limit: MaxBytes}
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return errMalformed
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return errMalformed
		}
		name, ok := key.(string)
		if !ok || fields[name] == nil {
			return errMalformed
		}
		if err := d.Decode(fields[name]); err != nil || *fields[name] == "" {
			return errMalformed
		}
		delete(fields, name)
	}
	if t, err := d.Token(); err != nil || t != json.Delim('}') || len(fields) != 0 {
		return errMalformed
	}
	if _, err := d.Token(); err != io.EOF {
		return errMalformed
	}
	return nil
}
