package garmin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func makeJWT(exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	payload, _ := json.Marshal(map[string]int64{"exp": exp.Unix()})
	return enc([]byte(`{"alg":"none"}`)) + "." + enc(payload) + ".sig"
}

type tokenServer struct {
	*httptest.Server
	calls atomic.Int32
	exp   time.Time
}

func newTokenServer(t *testing.T, exp time.Time) *tokenServer {
	ts := &tokenServer{exp: exp}
	ts.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != tokenPath {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "ApiKey k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Real API behaviour (verified 2026-12): the body is the bare JWT as
		// text, and a request with Accept: application/json is rejected (406).
		if a := r.Header.Get("Accept"); a == "application/json" {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		_, _ = w.Write([]byte(makeJWT(ts.exp)))
	}))
	t.Cleanup(ts.Close)
	return ts
}

func newAuth(ts *tokenServer, key, cache string) *Authenticator {
	return &Authenticator{BaseURL: ts.URL, APIKey: key, CachePath: cache, Now: func() time.Time { return testNow }}
}

func TestToken_ExchangesAndCaches(t *testing.T) {
	ts := newTokenServer(t, testNow.Add(24*time.Hour))
	cache := filepath.Join(t.TempDir(), "token.json")
	a := newAuth(ts, "k", cache)
	tok, err := a.Token(context.Background(), false)
	if err != nil || tok.AccessToken != makeJWT(ts.exp) || !tok.ExpiresAt.Equal(ts.exp.Truncate(time.Second)) {
		t.Fatalf("got %+v, %v", tok, err)
	}
	if _, err := a.Token(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if ts.calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", ts.calls.Load())
	}
	st, err := os.Stat(cache)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("cache perm: %v %v", st, err)
	}
	// A fresh Authenticator reads the cache from disk.
	if _, err := newAuth(ts, "k", cache).Token(context.Background(), false); err != nil || ts.calls.Load() != 1 {
		t.Fatalf("disk cache not used: %v calls=%d", err, ts.calls.Load())
	}
}

func TestToken_AcceptsJSONEnvelope(t *testing.T) {
	jwt := makeJWT(testNow.Add(24 * time.Hour))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": jwt})
	}))
	t.Cleanup(srv.Close)
	a := &Authenticator{BaseURL: srv.URL, APIKey: "k", Now: func() time.Time { return testNow }}
	tok, err := a.Token(context.Background(), false)
	if err != nil || tok.AccessToken != jwt {
		t.Fatalf("got %+v, %v", tok, err)
	}
}

func TestToken_CacheFileHasNoKey(t *testing.T) {
	ts := newTokenServer(t, testNow.Add(24*time.Hour))
	cache := filepath.Join(t.TempDir(), "token.json")
	key := "k"
	if _, err := newAuth(ts, key, cache).Token(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	raw, _ := os.ReadFile(cache)
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for k, v := range m {
		if s, ok := v.(string); ok && s == key {
			t.Fatalf("field %q holds the raw key", k)
		}
	}
}

func TestToken_RefreshesWhenUnderOneHour(t *testing.T) {
	ts := newTokenServer(t, testNow.Add(30*time.Minute))
	a := newAuth(ts, "k", filepath.Join(t.TempDir(), "token.json"))
	for i := 0; i < 2; i++ {
		if _, err := a.Token(context.Background(), false); err != nil {
			t.Fatal(err)
		}
	}
	if ts.calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", ts.calls.Load())
	}
}

func TestToken_DifferentKeyIgnoresCache(t *testing.T) {
	ts := newTokenServer(t, testNow.Add(24*time.Hour))
	cache := filepath.Join(t.TempDir(), "token.json")
	if _, err := newAuth(ts, "k", cache).Token(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	_, err := newAuth(ts, "other", cache).Token(context.Background(), false)
	if !errors.Is(err, ErrAuth) || ts.calls.Load() != 2 {
		t.Fatalf("err=%v calls=%d", err, ts.calls.Load())
	}
}

func TestToken_Force(t *testing.T) {
	ts := newTokenServer(t, testNow.Add(24*time.Hour))
	a := newAuth(ts, "k", filepath.Join(t.TempDir(), "token.json"))
	for _, force := range []bool{false, true} {
		if _, err := a.Token(context.Background(), force); err != nil {
			t.Fatal(err)
		}
	}
	if ts.calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", ts.calls.Load())
	}
}

func TestToken_401IsErrAuth(t *testing.T) {
	ts := newTokenServer(t, testNow.Add(24*time.Hour))
	_, err := newAuth(ts, "secret-bad-key", filepath.Join(t.TempDir(), "token.json")).Token(context.Background(), false)
	if !errors.Is(err, ErrAuth) {
		t.Fatalf("err = %v, want ErrAuth", err)
	}
	if strings.Contains(err.Error(), "secret-bad-key") {
		t.Fatal("error leaks the key")
	}
}

func TestToken_ServerErrorIsUpstream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	a := &Authenticator{BaseURL: srv.URL, APIKey: "k", CachePath: filepath.Join(t.TempDir(), "t.json")}
	if _, err := a.Token(context.Background(), false); !errors.Is(err, ErrUpstream) {
		t.Fatalf("err = %v, want ErrUpstream", err)
	}
}
