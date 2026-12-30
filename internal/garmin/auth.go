package garmin

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	tokenPath = "/personalapitoken-service/personal-api/personal-api-key/token"
	// minTokenLife is the remaining lifetime below which a cached token is refreshed.
	minTokenLife = time.Hour
)

// Token is a bearer JWT with its expiry.
type Token struct {
	AccessToken string
	ExpiresAt   time.Time
}

// Authenticator exchanges the API key for a bearer token and caches it on disk.
type Authenticator struct {
	BaseURL, APIKey, CachePath string
	HTTP                       *http.Client
	Now                        func() time.Time

	mem *cacheFile
}

// cacheFile is the on-disk token cache. It stores a hash of the key, never the key.
type cacheFile struct {
	KeySHA256   string    `json:"key_sha256"`
	AccessToken string    `json:"access_token"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (a *Authenticator) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Authenticator) keyHash() string {
	sum := sha256.Sum256([]byte(a.APIKey))
	return hex.EncodeToString(sum[:])
}

// Token returns a valid bearer token. A cached one is reused when issued for
// the same key and valid for more than an hour; force skips the cache.
func (a *Authenticator) Token(ctx context.Context, force bool) (Token, error) {
	if !force {
		if c := a.loadCache(); c != nil && c.ExpiresAt.Sub(a.now()) > minTokenLife {
			return Token{AccessToken: c.AccessToken, ExpiresAt: c.ExpiresAt}, nil
		}
	}
	tok, err := a.exchange(ctx)
	if err != nil {
		return Token{}, err
	}
	c := &cacheFile{KeySHA256: a.keyHash(), AccessToken: tok.AccessToken, ExpiresAt: tok.ExpiresAt}
	a.mem = c
	if err := a.saveCache(c); err != nil {
		return Token{}, fmt.Errorf("write token cache: %w", err)
	}
	return tok, nil
}

func (a *Authenticator) loadCache() *cacheFile {
	if a.mem != nil && a.mem.KeySHA256 == a.keyHash() {
		return a.mem
	}
	if a.CachePath == "" {
		return nil
	}
	raw, err := os.ReadFile(a.CachePath)
	if err != nil {
		return nil
	}
	var c cacheFile
	if json.Unmarshal(raw, &c) != nil || c.KeySHA256 != a.keyHash() || c.AccessToken == "" {
		return nil
	}
	return &c
}

// saveCache writes the cache atomically (temp file + rename) with mode 0600.
func (a *Authenticator) saveCache(c *cacheFile) error {
	if a.CachePath == "" {
		return nil
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	dir := filepath.Dir(a.CachePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".token-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, a.CachePath)
}

func (a *Authenticator) exchange(ctx context.Context) (Token, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(a.BaseURL, "/")+tokenPath, nil)
	if err != nil {
		return Token{}, errors.New("build token request")
	}
	req.Header.Set("Authorization", "ApiKey "+a.APIKey)
	// No Accept header: the token endpoint answers 406 to Accept: application/json.
	client := a.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		// Drop the *url.Error wrapper (keeps the message minimal) but keep the
		// inner error wrapped so errors.Is(err, context.Canceled) works.
		inner := err
		if u := errors.Unwrap(err); u != nil {
			inner = u
		}
		return Token{}, fmt.Errorf("%w: POST %s: %w", ErrUpstream, tokenPath, inner)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return Token{}, newHTTPError(http.MethodPost, tokenPath, resp.StatusCode, body)
	}
	jwt := parseTokenBody(body)
	if jwt == "" {
		return Token{}, fmt.Errorf("%w: POST %s: token missing in response", ErrUpstream, tokenPath)
	}
	exp, err := jwtExpiry(jwt)
	if err != nil {
		return Token{}, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	return Token{AccessToken: jwt, ExpiresAt: exp}, nil
}

// parseTokenBody extracts the JWT from a token response. The real API returns
// the bare JWT as text; a JSON object with access_token is tolerated too.
func parseTokenBody(body []byte) string {
	s := strings.TrimSpace(string(body))
	if strings.HasPrefix(s, "{") {
		var out struct {
			AccessToken string `json:"access_token"`
		}
		if json.Unmarshal(body, &out) != nil {
			return ""
		}
		return out.AccessToken
	}
	return s
}

// jwtExpiry reads exp from the JWT payload without verifying the signature.
func jwtExpiry(jwt string) (time.Time, error) {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return time.Time{}, errors.New("token is not a JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, errors.New("JWT payload is not base64url")
	}
	var p struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.Exp == 0 {
		return time.Time{}, errors.New("JWT payload has no exp")
	}
	return time.Unix(p.Exp, 0).UTC(), nil
}
