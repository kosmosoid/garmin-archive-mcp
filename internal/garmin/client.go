package garmin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/time/rate"
)

const (
	maxAttempts = 5
	baseBackoff = 2 * time.Second
	maxBackoff  = 5 * time.Minute
	maxBodySize = 64 << 20
)

// TokenSource provides bearer tokens; force requests a fresh one.
type TokenSource interface {
	Token(ctx context.Context, force bool) (Token, error)
}

// Client is a rate-limited, budgeted, single-threaded Garmin API client.
type Client struct {
	BaseURL string
	Auth    TokenSource
	HTTP    *http.Client
	Limiter *rate.Limiter
	Budget  int
	// Sleep waits for d or until ctx is done (returning ctx.Err()). Nil uses a timer.
	Sleep func(context.Context, time.Duration) error

	used int
}

// DefaultLimiter allows one request per second.
func DefaultLimiter() *rate.Limiter { return rate.NewLimiter(1, 1) }

// Used returns the number of HTTP calls made (retries included).
func (c *Client) Used() int { return c.used }

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Get performs a GET. 200 returns the body; 204 and 404 mean no data and
// return (status, nil, nil); other outcomes return an error.
func (c *Client) Get(ctx context.Context, path string, q url.Values) (int, []byte, error) {
	status, body, err := c.do(ctx, path, q, "application/json")
	if err != nil {
		return status, nil, err
	}
	return status, body, nil
}

// Download fetches a binary resource; "no data" statuses are an error here.
func (c *Client) Download(ctx context.Context, path string) ([]byte, error) {
	status, body, err := c.do(ctx, path, nil, "*/*") // the download service answers 406 to application/json
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, newHTTPError(http.MethodGet, path, status, nil)
	}
	return body, nil
}

func (c *Client) do(ctx context.Context, path string, q url.Values, accept string) (int, []byte, error) {
	u := strings.TrimRight(c.BaseURL, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	reauthed := false
	force := false
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return 0, nil, err
		}
		if c.used >= c.Budget {
			return 0, nil, ErrBudget
		}
		tok, err := c.Auth.Token(ctx, force)
		force = false
		if err != nil {
			return 0, nil, err
		}
		if c.Limiter != nil {
			if err := c.Limiter.Wait(ctx); err != nil {
				return 0, nil, err
			}
		}
		c.used++
		status, body, retryAfter, err := c.once(ctx, u, tok, accept)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return 0, nil, cerr
			}
			lastErr = fmt.Errorf("%w: GET %s: %w", ErrUpstream, path, err)
		} else {
			switch {
			case status == http.StatusOK:
				return status, body, nil
			case status == http.StatusNoContent || status == http.StatusNotFound:
				return status, nil, nil
			case status == http.StatusUnauthorized || status == http.StatusForbidden:
				herr := newHTTPError(http.MethodGet, path, status, body)
				if reauthed {
					return status, nil, herr
				}
				reauthed = true
				force = true
				attempt-- // reauth does not consume a retry attempt
				continue
			case status == http.StatusTooManyRequests || status >= 500:
				lastErr = newHTTPError(http.MethodGet, path, status, body)
			default:
				return status, nil, newHTTPError(http.MethodGet, path, status, body)
			}
		}
		if attempt == maxAttempts-1 {
			break
		}
		delay := retryAfter
		if delay <= 0 {
			delay = baseBackoff << attempt
		}
		if delay > maxBackoff {
			delay = maxBackoff
		}
		if err := c.sleep(ctx, delay); err != nil {
			return 0, nil, err
		}
	}
	return 0, nil, lastErr
}

// once sends one request. The returned error never contains headers.
func (c *Client) once(ctx context.Context, u string, tok Token, accept string) (int, []byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, 0, errors.New("build request")
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Accept", accept)
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		if inner := errors.Unwrap(err); inner != nil {
			err = inner // drop the *url.Error wrapper carrying the full URL
		}
		return 0, nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodySize))
	if err != nil {
		return 0, nil, 0, err
	}
	var ra time.Duration
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s > 0 {
		ra = time.Duration(s) * time.Second
	}
	return resp.StatusCode, body, ra, nil
}
