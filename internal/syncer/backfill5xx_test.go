package syncer

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/kosmosoid/garmin-archive-mcp/internal/catalog"
	"github.com/kosmosoid/garmin-archive-mcp/internal/garmin"
)

const wPath = "/weight-service/weight/all/"

// wRange returns the dates of a weight request ("/weight-service/weight/all/{from}/{to}").
func wRange(path string) (from, to string, ok bool) {
	if !strings.HasPrefix(path, wPath) {
		return "", "", false
	}
	parts := strings.Split(strings.TrimPrefix(path, wPath), "/")
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func span(path string) int {
	a, b, ok := wRange(path)
	if !ok {
		return 0
	}
	f, err1 := catalog.ParseDate(a)
	t, err2 := catalog.ParseDate(b)
	if err1 != nil || err2 != nil {
		return 0
	}
	n := 1
	for d := f; d.Before(t); d = d.AddDays(1) {
		n++
	}
	return n
}

func http500(path string) error {
	return &garmin.HTTPError{Method: "GET", Path: path, Status: 500}
}

func wKeys(t *testing.T, r *runner) []string {
	t.Helper()
	rows, err := r.db.Query(`SELECT DISTINCT key FROM raw_versions WHERE endpoint='weight' ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		rows.Scan(&k)
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBackfill_5xxOnLongRangeSplitsInto31DayChunks(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 100000}
	f.resp = func(path string, _ url.Values) (int, []byte, error) {
		if span(path) > 31 {
			return 0, nil, http500(path)
		}
		return 0, nil, nil
	}
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-200)))
	if res.Err != nil {
		t.Fatalf("run error: %v", res.Err)
	}
	st, _, _ := db.GetState("weight")
	if !st.Done {
		t.Error("weight backfill not done")
	}
	r := &runner{db: db}
	keys := wKeys(t, r)
	if len(keys) < 7 {
		t.Fatalf("weight keys = %v, want the 198 backfill days split into <=31-day chunks", keys)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM backfill_retry`).Scan(&n)
	if n != 0 {
		t.Errorf("retry rows = %d, want 0", n)
	}
}

func TestBackfill_Persistent5xxChunkIsQueuedAndRetriedLater(t *testing.T) {
	db, p := newEnv(t)
	bad := today.AddDays(-40).String() // inside one 31-day sub-chunk
	failing := true
	f := &fakeFetcher{budget: 100000}
	f.resp = func(path string, _ url.Values) (int, []byte, error) {
		from, to, ok := wRange(path)
		if !ok {
			return 0, nil, nil
		}
		if span(path) > 31 {
			return 0, nil, http500(path)
		}
		if failing && from <= bad && bad <= to {
			return 0, nil, http500(path)
		}
		return 0, nil, nil
	}
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-200)))
	if res.Err != nil {
		t.Fatalf("one bad chunk must not stop the run: %v", res.Err)
	}
	if st, _, _ := db.GetState("weight"); !st.Done {
		t.Error("the weight backfill must go past the bad chunk")
	}
	if st, _, _ := db.GetState("hrv_range"); !st.Done {
		t.Error("other endpoints must still be backfilled")
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM backfill_retry WHERE endpoint='weight'`).Scan(&n)
	if n != 1 {
		t.Fatalf("retry rows = %d, want 1", n)
	}

	failing = false
	f.calls = nil
	o := opts(today.AddDays(-200))
	res = Run(context.Background(), f, db, p, o)
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	db.QueryRow(`SELECT COUNT(*) FROM backfill_retry`).Scan(&n)
	if n != 0 {
		t.Errorf("retry rows after successful retry = %d, want 0", n)
	}
	found := false
	for _, k := range wKeys(t, &runner{db: db}) {
		if parts := strings.Split(k, ".."); len(parts) == 2 && parts[0] <= bad && bad <= parts[1] {
			found = true
		}
	}
	if !found {
		t.Error("the retried chunk was not archived")
	}
}

func TestBackfill_Repeated5xxStillHaltsTheRun(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 100000}
	f.resp = func(path string, _ url.Values) (int, []byte, error) {
		if span(path) > 3 { // every history chunk fails
			return 0, nil, http500(path)
		}
		return 0, nil, nil
	}
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-200)))
	if res.Err == nil {
		t.Fatal("a Garmin outage on history requests must stop the run")
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM backfill_retry`).Scan(&n)
	if n != maxConsecutiveSkips {
		t.Errorf("queued chunks = %d, want %d", n, maxConsecutiveSkips)
	}
}

func TestBackfill_429IsNotSplit(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 100000}
	f.resp = func(path string, _ url.Values) (int, []byte, error) {
		if span(path) > 31 {
			return 0, nil, &garmin.HTTPError{Method: "GET", Path: path, Status: 429}
		}
		return 0, nil, nil
	}
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-200)))
	if res.Err == nil {
		t.Fatal("429 must halt the run")
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM backfill_retry`).Scan(&n)
	if n != 0 {
		t.Errorf("retry rows = %d, want 0", n)
	}
}
