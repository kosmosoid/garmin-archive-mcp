package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
)

// desktopServer is one mcpServers entry of the Claude app configuration.
type desktopServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env,omitempty"`
}

// desktopConfigWith returns the Claude app configuration at path with our
// server set to entry, or nil if it is already there. All other settings keep
// their exact values. A missing or empty file counts as an empty configuration.
func desktopConfigWith(path string, entry desktopServer) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	cfg := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, err
		}
		if cfg == nil {
			return nil, errors.New("not a JSON object")
		}
	}
	servers := map[string]json.RawMessage{}
	if r, ok := cfg["mcpServers"]; ok {
		if err := json.Unmarshal(r, &servers); err != nil {
			return nil, fmt.Errorf("mcpServers: %w", err)
		}
		if servers == nil { // "mcpServers": null
			servers = map[string]json.RawMessage{}
		}
	}
	if r, ok := servers[serverName]; ok {
		var have desktopServer
		if json.Unmarshal(r, &have) == nil && reflect.DeepEqual(have, entry) {
			return nil, nil
		}
	}
	if servers[serverName], err = encodeJSON(entry, ""); err != nil {
		return nil, err
	}
	if cfg["mcpServers"], err = encodeJSON(servers, ""); err != nil {
		return nil, err
	}
	return encodeJSON(cfg, "  ")
}

// encodeJSON is json.Marshal without HTML escaping.
func encodeJSON(v any, indent string) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", indent)
	err := e.Encode(v)
	return b.Bytes(), err
}

// replaceWithBackup atomically replaces path with content, keeping its mode.
// An existing file is copied first; the copy's path is returned.
func replaceWithBackup(path string, content []byte) (backup string, err error) {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		path = r
	}
	mode := os.FileMode(0o600)
	old, err := os.ReadFile(path)
	switch {
	case err == nil:
		st, err := os.Stat(path)
		if err != nil {
			return "", err
		}
		mode = st.Mode().Perm()
		backup = path + ".before-" + serverName
		if err := os.WriteFile(backup, old, 0o600); err != nil {
			return "", err
		}
	case !errors.Is(err, os.ErrNotExist):
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".claude-config-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(content)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	return backup, os.Rename(f.Name(), path)
}
