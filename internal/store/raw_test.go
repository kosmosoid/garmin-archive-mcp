package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func openTemp(t *testing.T) (*DB, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "garmin.db")
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, p
}

func countRows(t *testing.T, db *DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func TestPutRaw_InvalidJSONIsErrInvalidBody(t *testing.T) {
	db, _ := openTemp(t)
	_, err := db.PutRaw("sleep", "2026-12-01", 200, []byte(`{"a":`), t0)
	if !errors.Is(err, ErrInvalidBody) {
		t.Fatalf("err = %v, want ErrInvalidBody", err)
	}
	if has, _ := db.Has("sleep", "2026-12-01"); has {
		t.Error("invalid body stored")
	}
}

func TestPutRaw_SameBodyNoNewVersion(t *testing.T) {
	db, _ := openTemp(t)
	ch, err := db.PutRaw("steps", "2026-12-01", 200, []byte(`{"a":1}`), t0)
	if err != nil || !ch {
		t.Fatalf("first: changed=%v err=%v", ch, err)
	}
	ch, err = db.PutRaw("steps", "2026-12-01", 200, []byte("  {\"a\":1}\n"), t0.Add(time.Hour))
	if err != nil || ch {
		t.Fatalf("second: changed=%v err=%v", ch, err)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM raw_versions"); n != 1 {
		t.Fatalf("rows=%d", n)
	}
}

func TestPutRaw_ChangedBodyAppends(t *testing.T) {
	db, _ := openTemp(t)
	db.PutRaw("steps", "k", 200, []byte(`{"a":1}`), t0)
	ch, err := db.PutRaw("steps", "k", 200, []byte(`{"a":2}`), t0.Add(time.Hour))
	if err != nil || !ch {
		t.Fatalf("changed=%v err=%v", ch, err)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM raw_versions"); n != 2 {
		t.Fatalf("rows=%d", n)
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM raw_versions WHERE body_json='{"a":1}'`); n != 1 {
		t.Fatal("old version lost")
	}
	var got string
	for r, err := range db.LatestRaw("steps") {
		if err != nil {
			t.Fatal(err)
		}
		got = string(r.Body)
	}
	if got != `{"a":2}` {
		t.Fatalf("latest=%s", got)
	}
}

func TestPutRaw_EmptyAfterDataKeepsNonEmptyLatest(t *testing.T) {
	db, _ := openTemp(t)
	db.PutRaw("e", "k", 200, []byte(`{"a":1}`), t0)
	for i, body := range []string{"[]", "", "null", "{}"} {
		ch, err := db.PutRaw("e", "k", 200, []byte(body), t0.Add(time.Duration(i+1)*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if ch != (i == 0) {
			t.Fatalf("body %q changed=%v", body, ch)
		}
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM raw_latest WHERE body_json IS NULL"); n != 1 {
		t.Fatalf("raw_latest empty rows=%d", n)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM raw_latest_nonempty WHERE body_json='{\"a\":1}'"); n != 1 {
		t.Fatalf("nonempty rows=%d", n)
	}
	rows := 0
	for r, err := range db.LatestRaw("e") {
		if err != nil {
			t.Fatal(err)
		}
		rows++
		if string(r.Body) != `{"a":1}` || !r.FetchedAt.Equal(t0) {
			t.Fatalf("row %+v", r)
		}
	}
	if rows != 1 {
		t.Fatalf("rows=%d", rows)
	}
	if ok, _ := db.Has("e", "k"); !ok {
		t.Fatal("Has false")
	}
	if ok, _ := db.Has("e", "zz"); ok {
		t.Fatal("Has true for missing")
	}
}

func TestPutRaw_NonSuccessStatusStoredEmpty(t *testing.T) {
	db, _ := openTemp(t)
	if ch, err := db.PutRaw("e", "k", 404, []byte(`{"error":"x"}`), t0); err != nil || !ch {
		t.Fatalf("changed=%v err=%v", ch, err)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM raw_versions WHERE body_json IS NULL AND http_status=404"); n != 1 {
		t.Fatal("expected NULL body for 404")
	}
}

func TestOpenReadOnly_RejectsWrites(t *testing.T) {
	db, p := openTemp(t)
	db.PutRaw("e", "k", 200, []byte(`{"a":1}`), t0)
	ro, err := OpenReadOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	var n int
	if err := ro.QueryRow("SELECT COUNT(*) FROM raw_versions").Scan(&n); err != nil || n != 1 {
		t.Fatalf("read n=%d err=%v", n, err)
	}
	if _, err := ro.Exec("DELETE FROM raw_versions"); err == nil {
		t.Fatal("write succeeded on read-only handle")
	}
}

func TestMigrations_Idempotent(t *testing.T) {
	db, p := openTemp(t)
	db.Close()
	db2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if n := countRows(t, db2, "SELECT COUNT(*) FROM schema_migrations"); n != 7 {
		t.Fatalf("migrations=%d", n)
	}
}

func TestStateRunsMetaErrors(t *testing.T) {
	db, _ := openTemp(t)
	if _, ok, err := db.GetState("x"); err != nil || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	in := State{BackfillCursor: "2026-01-01", OldestDate: "2025-01-01", Done: true, UpdatedAt: t0}
	if err := db.SetState("x", in); err != nil {
		t.Fatal(err)
	}
	in.Done = false
	if err := db.SetState("x", in); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.GetState("x")
	if err != nil || !ok || got.Done || got.BackfillCursor != "2026-01-01" || got.OldestDate != "2025-01-01" || !got.UpdatedAt.Equal(t0) {
		t.Fatalf("got %+v ok=%v err=%v", got, ok, err)
	}
	if err := db.StartRun(t0); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishRun(t0, t0.Add(time.Minute), false, 5, "boom", true); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM sync_runs WHERE ok=0 AND requests=5 AND auth_failed=1 AND error='boom' AND finished_at IS NOT NULL"); n != 1 {
		t.Fatal("run not finished")
	}
	if _, ok, _ := db.Meta("k"); ok {
		t.Fatal("meta present")
	}
	db.SetMeta("k", "v1")
	db.SetMeta("k", "v2")
	if v, ok, err := db.Meta("k"); err != nil || !ok || v != "v2" {
		t.Fatalf("meta %q %v %v", v, ok, err)
	}
	if err := db.LogError("e", "k", "msg"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, "SELECT COUNT(*) FROM sync_errors"); n != 1 {
		t.Fatal("error not logged")
	}
}
