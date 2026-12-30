package garmin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeTokens struct {
	forced, calls int
}

func (f *fakeTokens) Token(_ context.Context, force bool) (Token, error) {
	f.calls++
	if force {
		f.forced++
		return Token{AccessToken: "fresh-secret-jwt"}, nil
	}
	return Token{AccessToken: "old-secret-jwt"}, nil
}

func newTestClient(url string, budget int) (*Client, *fakeTokens, *[]time.Duration) {
	ft := &fakeTokens{}
	var delays []time.Duration
	return &Client{
		BaseURL: url, Auth: ft, Budget: budget,
		Sleep: func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil },
	}, ft, &delays
}

func TestGet_204ReturnsNoData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer srv.Close()
	c, _, _ := newTestClient(srv.URL, 10)
	st, body, err := c.Get(context.Background(), "/x", nil)
	if st != 204 || body != nil || err != nil {
		t.Fatalf("got %d %v %v", st, body, err)
	}
}

func TestGet_404ReturnsNoData(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }))
	defer srv.Close()
	c, _, _ := newTestClient(srv.URL, 10)
	st, body, err := c.Get(context.Background(), "/x", nil)
	if st != 404 || body != nil || err != nil {
		t.Fatalf("got %d %v %v", st, body, err)
	}
}

func TestGet_401ReauthOnceThenOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fresh-secret-jwt" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	c, ft, _ := newTestClient(srv.URL, 10)
	st, body, err := c.Get(context.Background(), "/x", nil)
	if err != nil || st != 200 || string(body) != "ok" || ft.forced != 1 {
		t.Fatalf("got %d %q %v forced=%d", st, body, err, ft.forced)
	}
}

func TestGet_401Twice_ErrAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }))
	defer srv.Close()
	c, ft, _ := newTestClient(srv.URL, 10)
	_, _, err := c.Get(context.Background(), "/x", nil)
	if !errors.Is(err, ErrAuth) || ft.forced != 1 || c.Used() != 2 {
		t.Fatalf("err=%v forced=%d used=%d", err, ft.forced, c.Used())
	}
}

func TestGet_429HonorsRetryAfter(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	c, _, delays := newTestClient(srv.URL, 10)
	if _, _, err := c.Get(context.Background(), "/x", nil); err != nil {
		t.Fatal(err)
	}
	if len(*delays) != 1 || (*delays)[0] != 7*time.Second {
		t.Fatalf("delays=%v", *delays)
	}
}

func TestGet_5xxBackoffThenErrUpstream(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.WriteHeader(503)
	}))
	defer srv.Close()
	c, _, delays := newTestClient(srv.URL, 100)
	_, _, err := c.Get(context.Background(), "/x", nil)
	if !errors.Is(err, ErrUpstream) || n.Load() != 5 {
		t.Fatalf("err=%v attempts=%d", err, n.Load())
	}
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}
	if len(*delays) != 4 {
		t.Fatalf("delays=%v", *delays)
	}
	for i, w := range want {
		if (*delays)[i] != w {
			t.Fatalf("delays=%v", *delays)
		}
	}
}

func TestGet_Other4xxIsNotAuthOrUpstream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) }))
	defer srv.Close()
	c, _, delays := newTestClient(srv.URL, 10)
	st, _, err := c.Get(context.Background(), "/x", nil)
	var he *HTTPError
	if st != 400 || !errors.As(err, &he) || errors.Is(err, ErrAuth) || errors.Is(err, ErrUpstream) || len(*delays) != 0 {
		t.Fatalf("st=%d err=%v delays=%v", st, err, *delays)
	}
}

func TestHTTPError_IsMatrix(t *testing.T) {
	cases := []struct {
		status         int
		auth, upstream bool
	}{
		{401, true, false}, {403, true, false}, {400, false, false}, {404, false, false},
		{429, false, true}, {500, false, true}, {503, false, true},
	}
	for _, tc := range cases {
		e := &HTTPError{Method: "GET", Path: "/x", Status: tc.status}
		if errors.Is(e, ErrAuth) != tc.auth || errors.Is(e, ErrUpstream) != tc.upstream {
			t.Errorf("status %d: auth=%v upstream=%v", tc.status, errors.Is(e, ErrAuth), errors.Is(e, ErrUpstream))
		}
	}
}

func TestGet_BudgetExhausted(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	c, _, _ := newTestClient(srv.URL, 2)
	for i := 0; i < 2; i++ {
		if _, _, err := c.Get(context.Background(), "/x", nil); err != nil {
			t.Fatal(err)
		}
	}
	_, _, err := c.Get(context.Background(), "/x", nil)
	if !errors.Is(err, ErrBudget) || n.Load() != 2 {
		t.Fatalf("err=%v server=%d", err, n.Load())
	}
}

func TestHTTPError_NoAuthHeaderInMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) }))
	defer srv.Close()
	c, _, _ := newTestClient(srv.URL, 10)
	_, _, err := c.Get(context.Background(), "/x", nil)
	if err == nil || strings.Contains(err.Error(), "secret-jwt") || strings.Contains(err.Error(), "Bearer") {
		t.Fatalf("err=%v", err)
	}
}

func TestGet_CanceledSleepReturnsCtxErr(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	c := &Client{BaseURL: srv.URL, Auth: &fakeTokens{}, Budget: 10}
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	_, _, err := c.Get(ctx, "/x", nil)
	if !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
}

func TestExchange_CancelIsContextCanceled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	a := &Authenticator{BaseURL: srv.URL, APIKey: "k"}
	_, err := a.Token(ctx, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
}

func TestDownload_ReturnsBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("FIT")) }))
	defer srv.Close()
	c, _, _ := newTestClient(srv.URL, 10)
	b, err := c.Download(context.Background(), "/f")
	if err != nil || string(b) != "FIT" {
		t.Fatalf("%q %v", b, err)
	}
}

func TestDownload_DoesNotRequestJSON(t *testing.T) {
	// The real download service answers 406 to "Accept: application/json".
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Accept"), "application/json") {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		w.Write([]byte("ZIP"))
	}))
	defer srv.Close()
	c, _, _ := newTestClient(srv.URL, 10)
	got, err := c.Download(context.Background(), "/download-service/files/activity/1")
	if err != nil || string(got) != "ZIP" {
		t.Fatalf("Download = %q, %v", got, err)
	}
}
