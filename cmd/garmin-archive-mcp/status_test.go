package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

func TestWriteStatus(t *testing.T) {
	dir := t.TempDir()
	paths := config.Paths{FITDir: filepath.Join(dir, "fit")}
	db, err := store.Open(filepath.Join(dir, "garmin.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SetState("steps", store.State{}); err != nil {
		t.Fatal(err)
	}
	if err := db.LogError("steps", "2026-01-01", "boom"); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := writeStatus(&b, db, paths, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Data freshness", "steps:", "Activities: 0, FIT files: 0", "boom"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
}
