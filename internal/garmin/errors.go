// Package garmin talks to the Garmin Connect Personal API.
package garmin

import (
	"errors"
	"fmt"
)

var (
	// ErrAuth means the API key or token was rejected.
	ErrAuth = errors.New("garmin: authentication failed")
	// ErrBudget means the per-run request budget is exhausted.
	ErrBudget = errors.New("garmin: request budget exhausted")
	// ErrUpstream means Garmin returned an unexpected error.
	ErrUpstream = errors.New("garmin: upstream error")
)

// maxBodyBytes caps the response body kept in an HTTPError.
const maxBodyBytes = 512

// HTTPError describes a failed HTTP call. It never carries headers.
type HTTPError struct {
	Method, Path string
	Status       int
	Body         string
}

// newHTTPError builds an HTTPError, truncating body to 512 bytes.
func newHTTPError(method, path string, status int, body []byte) *HTTPError {
	if len(body) > maxBodyBytes {
		body = body[:maxBodyBytes]
	}
	return &HTTPError{Method: method, Path: path, Status: status, Body: string(body)}
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d", e.Method, e.Path, e.Status)
}

// Is maps 401/403 to ErrAuth and 429/5xx to ErrUpstream. Other 4xx statuses
// match neither, so one bad request does not abort a whole sync run.
func (e *HTTPError) Is(target error) bool {
	switch target {
	case ErrAuth:
		return e.Status == 401 || e.Status == 403
	case ErrUpstream:
		return e.Status == 429 || e.Status >= 500
	}
	return false
}
