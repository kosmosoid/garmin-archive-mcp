package derive

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/fitparse"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

const sampleID = "1000000001"

func putActivity(t *testing.T, db *store.DB) {
	t.Helper()
	if _, err := db.PutRaw("activity", sampleID, 200, fixture(t, "activity"), t0); err != nil {
		t.Fatal(err)
	}
}

// fitDir returns a FIT directory holding the sample archive as <id>.zip.
func fitDir(t *testing.T) config.Paths {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fit", "sample.zip"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, sampleID+".zip"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return config.Paths{FITDir: dir}
}

func TestRebuild_ActivityWithFIT(t *testing.T) {
	db := newDB(t)
	putActivity(t, db)
	p := fitDir(t)
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	var name, typ, startUTC, startLocal string
	var dist, avgHR float64
	var hasFIT int
	var deleted *string
	queryRow(t, db, "SELECT name, type, start_utc, start_local, distance_m, avg_hr, has_fit, deleted_in_garmin_at FROM activities WHERE id='"+sampleID+"'",
		&name, &typ, &startUTC, &startLocal, &dist, &avgHR, &hasFIT, &deleted)
	if name != "Walking" || typ != "walking" || startUTC != "2026-12-09T04:00:00Z" || startLocal != "2026-12-09T10:00:00" ||
		dist != 4000 || avgHR != 110 || hasFIT != 1 || deleted != nil {
		t.Fatalf("got %q %q %q %q %v %v %d %v", name, typ, startUTC, startLocal, dist, avgHR, hasFIT, deleted)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activity_laps WHERE activity_id='"+sampleID+"'"); n == 0 {
		t.Fatal("no laps")
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activity_records WHERE activity_id='"+sampleID+"'"); n == 0 {
		t.Fatal("no records")
	}
	// Rebuild is idempotent.
	before := count(t, db, "SELECT COUNT(*) FROM activity_records")
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if after := count(t, db, "SELECT COUNT(*) FROM activity_records"); after != before {
		t.Fatalf("records %d -> %d", before, after)
	}
}

func TestRebuild_ActivityWithoutFIT(t *testing.T) {
	db := newDB(t)
	putActivity(t, db)
	if err := Rebuild(context.Background(), db, config.Paths{FITDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activities WHERE has_fit=0"); n != 1 {
		t.Fatalf("activities without fit = %d", n)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activity_records"); n != 0 {
		t.Fatalf("records = %d", n)
	}
}

func TestRebuild_CorruptFITDoesNotFail(t *testing.T) {
	db := newDB(t)
	putActivity(t, db)
	p := config.Paths{FITDir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(p.FITDir, sampleID+".zip"), []byte("not a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activities WHERE has_fit=0"); n != 1 {
		t.Fatalf("has_fit=0 rows = %d", n)
	}
}

func TestRebuild_NewestFITVersionWins(t *testing.T) {
	db := newDB(t)
	putActivity(t, db)
	p := fitDir(t)
	// A newer (corrupt) version shadows the primary file, so the activity ends up without FIT data.
	if err := os.WriteFile(filepath.Join(p.FITDir, sampleID+".20261210T000000.zip"), []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activities WHERE has_fit=1"); n != 0 {
		t.Fatalf("newest version not used: has_fit=1 rows = %d", n)
	}
}

// countParses counts FIT parses during the test.
func countParses(t *testing.T) *int {
	t.Helper()
	n := new(int)
	orig := parseFIT
	parseFIT = func(path string) (fitparse.Parsed, error) {
		*n++
		return orig(path)
	}
	t.Cleanup(func() { parseFIT = orig })
	return n
}

func TestRebuild_UnchangedFITIsNotReparsed(t *testing.T) {
	db := newDB(t)
	putActivity(t, db)
	p := fitDir(t)
	parses := countParses(t)
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if *parses != 1 {
		t.Fatalf("first rebuild parsed %d files", *parses)
	}
	laps := count(t, db, "SELECT COUNT(*) FROM activity_laps")
	recs := count(t, db, "SELECT COUNT(*) FROM activity_records")
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if *parses != 1 {
		t.Errorf("unchanged FIT parsed again (%d parses)", *parses)
	}
	if count(t, db, "SELECT COUNT(*) FROM activity_laps") != laps || count(t, db, "SELECT COUNT(*) FROM activity_records") != recs {
		t.Error("laps/records changed on an incremental rebuild")
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activities WHERE has_fit=1"); n != 1 {
		t.Errorf("has_fit=1 rows = %d", n)
	}
	// A changed file (new mtime) is parsed again.
	path := filepath.Join(p.FITDir, sampleID+".zip")
	if err := os.Chtimes(path, t0, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if *parses != 2 {
		t.Errorf("changed FIT not re-parsed (%d parses)", *parses)
	}
	if count(t, db, "SELECT COUNT(*) FROM activity_records") != recs {
		t.Error("re-parse duplicated or lost records")
	}
	// RebuildFull re-parses everything.
	if err := RebuildFull(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if *parses != 3 {
		t.Errorf("RebuildFull did not re-parse (%d parses)", *parses)
	}
}

func TestRebuild_RemovedFITClearsRows(t *testing.T) {
	db := newDB(t)
	putActivity(t, db)
	p := fitDir(t)
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(p.FITDir, sampleID+".zip")); err != nil {
		t.Fatal(err)
	}
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activity_laps") + count(t, db, "SELECT COUNT(*) FROM activity_records"); n != 0 {
		t.Errorf("rows of a vanished FIT kept: %d", n)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activities WHERE has_fit=1"); n != 0 {
		t.Errorf("has_fit=1 rows = %d", n)
	}
}

func TestRebuild_ActivityGoneFromRawClearsFITRows(t *testing.T) {
	db := newDB(t)
	putActivity(t, db)
	p := fitDir(t)
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM raw_versions WHERE endpoint='activity'"); err != nil {
		t.Fatal(err)
	}
	if err := Rebuild(context.Background(), db, p); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activity_records"); n != 0 {
		t.Errorf("records of an unknown activity kept: %d", n)
	}
}

func TestRebuild_TombstoneSetsDeleted(t *testing.T) {
	db := newDB(t)
	putActivity(t, db)
	at := t0.Add(time.Hour).UTC().Format(time.RFC3339)
	if _, err := db.Exec("INSERT INTO activity_tombstones(id, deleted_in_garmin_at) VALUES(?,?)", sampleID, at); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO activity_tombstones(id, deleted_in_garmin_at) VALUES('999', ?)", at); err != nil {
		t.Fatal(err)
	}
	rebuild(t, db)
	var got string
	queryRow(t, db, "SELECT deleted_in_garmin_at FROM activities WHERE id='"+sampleID+"'", &got)
	if got != at {
		t.Fatalf("deleted_in_garmin_at = %q", got)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM activities"); n != 1 {
		t.Fatalf("activities = %d (tombstone without raw data must not create a row)", n)
	}
}
