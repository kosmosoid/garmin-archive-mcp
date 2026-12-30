package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func writeKey(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestResolveAPIKey_Precedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	defDir := filepath.Join(home, ".config", "garmin")
	if err := os.MkdirAll(defDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeKey(t, defDir, "connect-personal-api-key", "default-key\n")
	explicit := writeKey(t, t.TempDir(), "k", "\nfile-key\n")

	got, err := ResolveAPIKey(explicit, env(map[string]string{"GARMIN_PERSONAL_API_KEY": "env-key"}))
	if err != nil || got != "file-key" {
		t.Fatalf("file: got %q, %v", got, err)
	}
	got, err = ResolveAPIKey("", env(map[string]string{"GARMIN_PERSONAL_API_KEY": "  env-key \n"}))
	if err != nil || got != "env-key" {
		t.Fatalf("env: got %q, %v", got, err)
	}
	got, err = ResolveAPIKey("", env(nil))
	if err != nil || got != "default-key" {
		t.Fatalf("default: got %q, %v", got, err)
	}
}

func TestResolveAPIKey_ExplicitMissingFileErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope")
	_, err := ResolveAPIKey(missing, env(map[string]string{"GARMIN_PERSONAL_API_KEY": "env-key"}))
	if err == nil {
		t.Fatal("expected error for missing explicit key file")
	}
}

func TestResolveAPIKey_EmptyErrors(t *testing.T) {
	empty := writeKey(t, t.TempDir(), "k", " \n")
	if _, err := ResolveAPIKey(empty, env(nil)); err == nil {
		t.Fatal("expected error for empty key file")
	}
	t.Setenv("HOME", t.TempDir())
	if _, err := ResolveAPIKey("", env(map[string]string{"GARMIN_PERSONAL_API_KEY": "  "})); err == nil {
		t.Fatal("expected error for empty env key")
	}
	if _, err := ResolveAPIKey("", env(nil)); err == nil {
		t.Fatal("expected error when no key source exists")
	}
}

func TestResolveAPIKey_WarnsOnLoosePermissions(t *testing.T) {
	p := writeKey(t, t.TempDir(), "k", "secret-key")
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	old := warnOut
	warnOut = &buf
	defer func() { warnOut = old }()
	got, err := ResolveAPIKey(p, env(nil))
	if err != nil || got != "secret-key" {
		t.Fatalf("got %q, %v", got, err)
	}
	if !strings.Contains(buf.String(), "readable") {
		t.Fatalf("expected permission warning, got %q", buf.String())
	}
	if strings.Contains(buf.String(), "secret-key") {
		t.Fatal("warning leaked the key")
	}
}

func TestDefaultPaths_EnvOverride(t *testing.T) {
	root := filepath.Join(t.TempDir(), "data")
	t.Setenv("GARMIN_ARCHIVE_DATA_DIR", root)
	p, err := DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{p.DataDir, p.DB, p.FITDir, p.Token, p.Lock, p.NotifyState} {
		if !strings.HasPrefix(f, root) {
			t.Errorf("%s not inside %s", f, root)
		}
	}
	for _, dir := range []string{p.DataDir, p.FITDir} {
		st, err := os.Stat(dir)
		if err != nil || !st.IsDir() {
			t.Fatalf("%s not created: %v", dir, err)
		}
		if st.Mode().Perm() != 0o700 {
			t.Errorf("%s perm = %v, want 0700", dir, st.Mode().Perm())
		}
	}
	if filepath.Base(p.DB) != "garmin.db" || filepath.Base(p.Token) != "token.json" ||
		filepath.Base(p.Lock) != "sync.lock" || filepath.Base(p.NotifyState) != "notify-state.json" ||
		filepath.Base(p.FITDir) != "fit" {
		t.Errorf("unexpected file names: %+v", p)
	}
}
