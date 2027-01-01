// Package config resolves data paths and the Garmin Personal API key.
package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Paths lists every file and directory garmin-archive-mcp keeps on disk.
type Paths struct {
	DataDir, DB, FITDir, Token, Lock, NotifyState string
}

// warnOut receives non-fatal warnings; replaced in tests.
var warnOut io.Writer = os.Stderr

// DefaultPaths resolves the data directory (GARMIN_ARCHIVE_DATA_DIR overrides the
// macOS default) and creates it and the FIT directory with mode 0700.
func DefaultPaths() (Paths, error) {
	dir := os.Getenv("GARMIN_ARCHIVE_DATA_DIR")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, fmt.Errorf("resolve home dir: %w", err)
		}
		dir = filepath.Join(home, "Library", "Application Support", "garmin-archive-mcp")
	}
	p := Paths{
		DataDir:     dir,
		DB:          filepath.Join(dir, "garmin.db"),
		FITDir:      filepath.Join(dir, "fit"),
		Token:       filepath.Join(dir, "token.json"),
		Lock:        filepath.Join(dir, "sync.lock"),
		NotifyState: filepath.Join(dir, "notify-state.json"),
	}
	for _, d := range []string{p.DataDir, p.FITDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return Paths{}, fmt.Errorf("create %s: %w", d, err)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return Paths{}, fmt.Errorf("chmod %s: %w", d, err)
		}
	}
	return p, nil
}

// ResolveAPIKey returns the API key from, in order: keyFile, the
// GARMIN_PERSONAL_API_KEY env var, ~/.config/garmin/connect-personal-api-key.
// An explicit keyFile that cannot be read is an error (no fallback). The key
// is never included in errors or warnings.
func ResolveAPIKey(keyFile string, getenv func(string) string) (string, error) {
	if keyFile != "" {
		return readKeyFile(keyFile)
	}
	if v := getenv("GARMIN_PERSONAL_API_KEY"); v != "" {
		key := strings.TrimSpace(v)
		if key == "" {
			return "", errors.New("GARMIN_PERSONAL_API_KEY is empty")
		}
		return key, nil
	}
	def, err := DefaultKeyFile()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(def); err != nil {
		return "", errors.New("no API key: use --api-key-file, GARMIN_PERSONAL_API_KEY or " + def)
	}
	return readKeyFile(def)
}

// DefaultKeyFile is where the API key is looked up when neither a flag nor the
// environment names one.
func DefaultKeyFile() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return filepath.Join(home, ".config", "garmin", "connect-personal-api-key"), nil
}

// SaveAPIKey writes the key to path atomically with mode 0600.
func SaveAPIKey(path, key string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".key-*") // created with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(key + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func readKeyFile(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("API key file: %w", err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		fmt.Fprintf(warnOut, "warning: API key file %s is readable by group/others; run chmod 600\n", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("API key file: %w", err)
	}
	key := strings.TrimSpace(string(b))
	if key == "" {
		return "", fmt.Errorf("API key file %s is empty", path)
	}
	return key, nil
}
