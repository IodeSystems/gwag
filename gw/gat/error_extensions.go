package gat

import (
	"errors"
	"net/http"
)

// statusExtendedError wraps a handler error so the GraphQL surface exposes the
// originating HTTP status (and a string code) in the GraphQL error's
// `extensions`, while staying transparent to every other consumer: Error,
// Unwrap, and the GetStatus duck-type all delegate to the wrapped error.
//
// Why: over GraphQL every gat handler error otherwise comes back as a bare HTTP
// 400 with just a message, so a client can't tell a 401 from a 403 from a 500
// without string-matching. graphql-go's gqlerrors.FormatError copies
// Extensions() off the resolver error's OriginalError, so surfacing
// {status, code} here lets a client classify reliably (e.g. redirect to login
// on 401/403, show an error dialog on 5xx). gRPC/REST don't read extensions and
// are unaffected — they still see the same error + status.
type statusExtendedError struct {
	err    error
	status int
	fields []fieldError
}

func (e *statusExtendedError) Error() string  { return e.err.Error() }
func (e *statusExtendedError) Unwrap() error  { return e.err }
func (e *statusExtendedError) GetStatus() int { return e.status }

func (e *statusExtendedError) Extensions() map[string]any {
	x := map[string]any{
		"status": e.status,
		"code":   statusCodeName(e.status),
	}
	if len(e.fields) > 0 {
		// extensions.fields: [{path, message}], path in GraphQL argument
		// terms. Plain maps so any JSON encoder renders them.
		fs := make([]any, len(e.fields))
		for i, f := range e.fields {
			fs[i] = map[string]any{"path": f.Path, "message": f.Message}
		}
		x["fields"] = fs
	}
	return x
}

// ctxEndedError is an upstream call the caller's own context ended. It
// carries no status, so ErrorCode reads Canceled / DeadlineExceeded
// from the wrapped context error.
type ctxEndedError struct{ err error }

func (e *ctxEndedError) Error() string { return e.err.Error() }
func (e *ctxEndedError) Unwrap() error { return e.err }

// withStatusExtensions wraps a non-nil handler error so the GraphQL error
// carries status/code extensions. An error that already exposes Extensions is
// returned as-is; one with no usable status defaults to 500 — matching gat's
// pre-existing "unrecognised → internal" behavior.
func withStatusExtensions(err error) error {
	if err == nil {
		return nil
	}
	type extended interface {
		Extensions() map[string]any
	}
	if _, ok := err.(extended); ok {
		return err
	}
	if _, ok := err.(*ctxEndedError); ok {
		return err
	}
	status := http.StatusInternalServerError
	type statusError interface{ GetStatus() int }
	if se, ok := err.(statusError); ok {
		status = se.GetStatus()
	}
	var fields []fieldError
	var fe interface{ fieldErrors() []fieldError }
	if errors.As(err, &fe) {
		fields = fe.fieldErrors()
	}
	return &statusExtendedError{err: err, status: status, fields: fields}
}

// statusCodeName is the gRPC / Connect code name (Connect's spelling,
// e.g. "not_found") for an HTTP status, as in
// https://connectrpc.com/docs/protocol#error-codes read in reverse.
// What it cannot classify is "unknown". grpcgat maps statuses with the
// same table.
func statusCodeName(status int) string {
	switch status {
	case http.StatusBadRequest: // 400
		return "invalid_argument"
	case http.StatusUnauthorized: // 401
		return "unauthenticated"
	case http.StatusForbidden: // 403
		return "permission_denied"
	case http.StatusNotFound, http.StatusGone: // 404, 410
		return "not_found"
	case http.StatusConflict: // 409
		return "already_exists"
	case http.StatusPreconditionFailed: // 412
		return "failed_precondition"
	case http.StatusRequestEntityTooLarge, http.StatusTooManyRequests: // 413, 429
		return "resource_exhausted"
	case http.StatusNotImplemented: // 501
		return "unimplemented"
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout: // 502, 503, 504
		return "unavailable"
	}
	switch {
	case status >= 500:
		return "internal"
	case status >= 400:
		return "invalid_argument"
	}
	return "unknown"
}
