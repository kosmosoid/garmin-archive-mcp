package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

// syncEnv points the data dir and HOME at a temp dir (no default key file)
// and clears the key env var. It returns the data dir.
func syncEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", filepath.Join(dir, "home"))
	t.Setenv("GARMIN_ARCHIVE_DATA_DIR", filepath.Join(dir, "data"))
	t.Setenv("GARMIN_PERSONAL_API_KEY", "")
	// Never reach the real API, even by mistake.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GARMIN_PERSONAL_API_BASE_URL", srv.URL)
	return filepath.Join(dir, "data")
}

type execRecorder struct{ calls [][]string }

func (e *execRecorder) run(name string, args ...string) error {
	e.calls = append(e.calls, append([]string{name}, args...))
	return nil
}

type runRow struct{ ok, authFailed int }

func runsOf(t *testing.T, dataDir string) []runRow {
	t.Helper()
	db, err := store.Open(filepath.Join(dataDir, "garmin.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("SELECT ok, auth_failed FROM sync_runs WHERE finished_at IS NOT NULL ORDER BY started_at")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []runRow
	for rows.Next() {
		var r runRow
		if err := rows.Scan(&r.ok, &r.authFailed); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestSync_MissingKeyIsRecordedAsFailedRun(t *testing.T) {
	data := syncEnv(t)
	ex := &execRecorder{}
	var errOut bytes.Buffer
	if code := syncMain(context.Background(), nil, &errOut, ex.run); code != 1 {
		t.Fatalf("exit = %d", code)
	}
	runs := runsOf(t, data)
	if len(runs) != 1 || runs[0].ok != 0 || runs[0].authFailed != 1 {
		t.Fatalf("runs = %+v", runs)
	}
	if len(ex.calls) != 1 || ex.calls[0][0] != "osascript" {
		t.Errorf("auth notification not sent: %v", ex.calls)
	}
}

func TestSync_DatabaseOpenFailureNotifies(t *testing.T) {
	data := syncEnv(t)
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("test-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A directory where the database file should be makes Open fail.
	if err := os.MkdirAll(filepath.Join(data, "garmin.db", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	ex := &execRecorder{}
	var errOut bytes.Buffer
	if code := syncMain(context.Background(), []string{"--api-key-file", keyFile}, &errOut, ex.run); code != 1 {
		t.Fatalf("exit = %d", code)
	}
	if len(ex.calls) != 1 {
		t.Errorf("notification calls = %v", ex.calls)
	}
}

func TestSync_InterruptedRunFinishesNotOK(t *testing.T) {
	data := syncEnv(t)
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("test-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // as if SIGTERM arrived
	ex := &execRecorder{}
	var errOut bytes.Buffer
	if code := syncMain(ctx, []string{"--api-key-file", keyFile}, &errOut, ex.run); code != 1 {
		t.Fatalf("exit = %d (%s)", code, errOut.String())
	}
	runs := runsOf(t, data)
	if len(runs) != 1 || runs[0].ok != 0 || runs[0].authFailed != 0 {
		t.Fatalf("runs = %+v", runs)
	}
	if bytes.Contains(errOut.Bytes(), []byte("test-key")) {
		t.Error("API key printed")
	}
}

func TestSync_FailedStartRunIsReported(t *testing.T) {
	data := syncEnv(t)
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte("test-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(data, "garmin.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER no_runs BEFORE INSERT ON sync_runs BEGIN SELECT RAISE(ABORT, 'runs table broken'); END`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	var errOut bytes.Buffer
	if code := syncMain(context.Background(), []string{"--api-key-file", keyFile}, &errOut, (&execRecorder{}).run); code != 1 {
		t.Fatalf("exit = %d", code)
	}
	if !bytes.Contains(errOut.Bytes(), []byte("runs table broken")) || bytes.Contains(errOut.Bytes(), []byte("not found")) {
		t.Errorf("stderr = %q, want the StartRun error", errOut.String())
	}
}
