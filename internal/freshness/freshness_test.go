package freshness

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

var now = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

func run(t *testing.T, db *store.DB, started time.Time, ok int, af int) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO sync_runs(started_at, finished_at, ok, requests, auth_failed) VALUES(?,?,?,?,?)`,
		started.Format(time.RFC3339Nano), started.Add(time.Minute).Format(time.RFC3339Nano), ok, 1, af)
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T) *store.DB {
	db, err := store.Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestCompute_StaleAfter6h(t *testing.T) {
	db := open(t)
	f, err := Compute(db.DB, now)
	if err != nil || f.Warning == "" || f.LastSuccessUTC != nil {
		t.Fatalf("never synced: %+v %v", f, err)
	}
	run(t, db, now.Add(-5*time.Hour), 1, 0)
	if f, _ = Compute(db.DB, now); f.Warning != "" || f.LastSuccessUTC == nil {
		t.Fatalf("fresh: %+v", f)
	}
	if f, _ = Compute(db.DB, now.Add(2*time.Hour)); f.Warning == "" {
		t.Fatalf("expected stale warning: %+v", f)
	}
}

func TestCompute_AuthFailedWarning(t *testing.T) {
	db := open(t)
	run(t, db, now.Add(-time.Hour), 1, 0)
	run(t, db, now.Add(-30*time.Minute), 0, 1)
	f, err := Compute(db.DB, now)
	if err != nil || !f.AuthFailed || !strings.Contains(f.Warning, "personalApiToken") || f.ConsecutiveFailures != 1 {
		t.Fatalf("%+v %v", f, err)
	}
}

func TestCompute_ConsecutiveFailuresAndLatestDate(t *testing.T) {
	db := open(t)
	run(t, db, now.Add(-5*time.Hour), 1, 0)
	for i := 3; i >= 1; i-- {
		run(t, db, now.Add(-time.Duration(i)*time.Hour), 0, 0)
	}
	if _, err := db.Exec(`INSERT INTO days(date) VALUES('2026-12-08'),('2026-12-07')`); err != nil {
		t.Fatal(err)
	}
	f, err := Compute(db.DB, now)
	if err != nil || f.ConsecutiveFailures != 3 || f.AuthFailed || f.LatestDataDate != "2026-12-08" {
		t.Fatalf("%+v %v", f, err)
	}
}
