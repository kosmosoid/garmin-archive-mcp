package syncer

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/catalog"
	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/garmin"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

var today = catalog.Date{Y: 2026, M: 12, D: 9}

const searchPath = "/activitylist-service/activities/search/activities"

// fakeFetcher answers from a function and enforces a request budget.
type fakeFetcher struct {
	budget int
	used   int
	calls  []string
	resp   func(path string, q url.Values) (int, []byte, error)
}

func (f *fakeFetcher) Get(_ context.Context, path string, q url.Values) (int, []byte, error) {
	if f.used >= f.budget {
		return 0, nil, garmin.ErrBudget
	}
	f.used++
	call := path
	if len(q) > 0 {
		call += "?" + q.Encode()
	}
	f.calls = append(f.calls, call)
	if f.resp != nil {
		if st, b, err := f.resp(path, q); st != 0 || err != nil {
			return st, b, err
		}
	}
	switch path {
	case "/userprofile-service/userprofile/settings":
		return 200, []byte(`{"timeZone":"UTC"}`), nil
	case searchPath:
		return 200, []byte(`[{"startTimeLocal":"2026-12-01 07:00:00"}]`), nil
	}
	return 200, []byte(`{"v":1}`), nil
}

func (f *fakeFetcher) Download(context.Context, string) ([]byte, error) {
	return nil, errors.New("unused")
}
func (f *fakeFetcher) Used() int { return f.used }

func (f *fakeFetcher) count(sub string) int {
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, sub) {
			n++
		}
	}
	return n
}

func newEnv(t *testing.T) (*store.DB, config.Paths) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "garmin.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db, config.Paths{DataDir: dir, Lock: filepath.Join(dir, "sync.lock")}
}

func opts(since catalog.Date) Options {
	return Options{Since: &since, Today: today, Now: func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }}
}

func TestRun_IncrementalRefetchesLast3Days(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 1000}
	// Since = today-2 leaves nothing for the backfill (it starts at today-3).
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-2)))
	if res.Err != nil || res.BudgetExhausted {
		t.Fatalf("res = %+v", res)
	}
	for _, d := range []string{"2026-12-07", "2026-12-08", "2026-12-09"} {
		if f.count("/hrv-service/hrv/"+d) != 1 {
			t.Errorf("hrv %s not fetched once: %v", d, f.calls)
		}
	}
	if f.count("/hrv-service/hrv/2026-12-06") != 0 {
		t.Error("hrv 12-06 must not be fetched")
	}
	if f.count("/usersummary-service/stats/steps/daily/2026-12-07/2026-12-09") != 1 {
		t.Errorf("steps window missing: %v", f.calls)
	}
	if res.Requests != f.used || res.Changed == 0 {
		t.Errorf("requests=%d used=%d changed=%d", res.Requests, f.used, res.Changed)
	}
	// A second run re-fetches the same window; identical bodies add no versions.
	res2 := Run(context.Background(), f, db, p, opts(today.AddDays(-2)))
	if res2.Err != nil || res2.Changed != 0 {
		t.Errorf("second run: %+v", res2)
	}
}

func TestRun_CheckpointsBeforeBackfill(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 1000}
	o := opts(today.AddDays(-200))
	var at []int
	o.Checkpoint = func() { at = append(at, len(f.calls)) }
	if res := Run(context.Background(), f, db, p, o); res.Err != nil {
		t.Fatal(res.Err)
	}
	if len(at) != 2 {
		t.Fatalf("checkpoints = %v, want 2", at)
	}
	before := func(n int, sub string) bool { return strings.Contains(strings.Join(f.calls[:n], "\n"), sub) }
	if !before(at[0], "/hrv-service/hrv/2026-12-07") || before(at[0], searchPath) {
		t.Errorf("first checkpoint is not right after the last days: %v", f.calls[:at[0]])
	}
	if !before(at[1], searchPath) || before(at[1], "/hrv-service/hrv/2026-12-06") {
		t.Errorf("second checkpoint is not between activities and backfill: %v", f.calls[:at[1]])
	}
}

func TestRun_BackfillNewestFirstAndResumes(t *testing.T) {
	// Measure the static+incremental prefix with an empty backfill.
	db0, p0 := newEnv(t)
	f0 := &fakeFetcher{budget: 1000}
	Run(context.Background(), f0, db0, p0, opts(today.AddDays(-2)))
	n0 := f0.used

	since := today.AddDays(-200)
	db, p := newEnv(t)
	// daily_summaries_v2 goes first in 31-day chunks, then hrv_range newest first.
	v2e, _ := catalog.ByName("daily_summaries_v2")
	v2n := len(catalog.Chunks(v2e, since, today.AddDays(-3)))
	fb := &fakeFetcher{budget: n0 + v2n + 4}
	res := Run(context.Background(), fb, db, p, opts(since))
	if res.Err != nil || !res.BudgetExhausted {
		t.Fatalf("run B: %+v", res)
	}
	back := fb.calls[n0:]
	if len(back) != v2n+4 {
		t.Fatalf("backfill calls = %v", back)
	}
	for _, c := range back[:v2n] {
		if !strings.HasPrefix(c, "/usersummary-service/v2/dailysummaries") {
			t.Errorf("v2 backfill call = %s", c)
		}
	}
	if back[v2n] != "/hrv-service/hrv/daily/2026-11-06/2026-12-06" {
		t.Errorf("newest hrv_range chunk = %s", back[v2n])
	}
	st, ok, err := db.GetState("hrv_range")
	if err != nil || !ok || st.Done || st.BackfillCursor != "2026-08-04" {
		t.Errorf("state = %+v ok=%v err=%v", st, ok, err)
	}

	fc := &fakeFetcher{budget: 100000}
	res = Run(context.Background(), fc, db, p, opts(since))
	if res.Err != nil || res.BudgetExhausted {
		t.Fatalf("run C: %+v", res)
	}
	seen := map[string]bool{}
	for _, c := range back {
		seen[c] = true
	}
	for _, c := range fc.calls[n0:] {
		if seen[c] {
			t.Errorf("backfill key requested twice: %s", c)
		}
	}
	if fc.count("/hrv-service/hrv/daily/2026-07-05/2026-08-04") != 1 {
		t.Errorf("resume did not continue from the cursor (%d backfill calls)", len(fc.calls)-n0)
	}
	if st, _, _ := db.GetState("hrv_range"); !st.Done {
		t.Errorf("hrv_range not done: %+v", st)
	}
	// Third run: everything is done, only static + incremental remain.
	fd := &fakeFetcher{budget: 100000}
	Run(context.Background(), fd, db, p, opts(since))
	// n0 includes the women's health probe (one request: the first sample
	// finds data), which is not repeated within 30 days.
	if fd.used != n0-1 {
		t.Errorf("third run used %d, want %d", fd.used, n0-1)
	}
}

func TestRun_ErrAuthStopsRun(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 1000, resp: func(path string, _ url.Values) (int, []byte, error) {
		if strings.HasPrefix(path, "/hrv-service/hrv/daily/") {
			return 0, nil, &garmin.HTTPError{Method: "GET", Path: path, Status: 401}
		}
		return 0, nil, nil
	}}
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-30)))
	if !errors.Is(res.Err, garmin.ErrAuth) {
		t.Fatalf("Err = %v", res.Err)
	}
	if !strings.HasPrefix(f.calls[len(f.calls)-1], "/hrv-service/hrv/daily/") {
		t.Errorf("run continued after auth error: last=%s", f.calls[len(f.calls)-1])
	}
}

func TestRun_RecentDay5xxIsLoggedAndRunContinues(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 1000, resp: func(path string, _ url.Values) (int, []byte, error) {
		if strings.HasPrefix(path, "/nutrition-service/food/logs/") {
			return 0, nil, &garmin.HTTPError{Method: "GET", Path: path, Status: 500}
		}
		return 0, nil, nil
	}}
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-2)))
	if res.Err != nil {
		t.Fatalf("Err = %v", res.Err)
	}
	if f.count("/wellnessactivity-service/activity/summary/range/") == 0 || f.count(searchPath) == 0 {
		t.Errorf("endpoints after the failing one were not fetched: %v", f.calls)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM sync_errors WHERE endpoint = 'nutrition'`).Scan(&n)
	if n != 1 || f.count("/nutrition-service/") != 1 {
		t.Errorf("nutrition: %d errors logged, %d requests; want 1 and 1 (the endpoint is skipped after its first failure)", n, f.count("/nutrition-service/"))
	}
}

func TestRun_UpstreamErrorStopsRun(t *testing.T) {
	db, p := newEnv(t)
	// Every endpoint fails: an outage halts the run instead of logging each request.
	f := &fakeFetcher{budget: 1000, resp: func(path string, _ url.Values) (int, []byte, error) {
		if path != "/userprofile-service/userprofile/settings" {
			return 0, nil, &garmin.HTTPError{Method: "GET", Path: path, Status: 503}
		}
		return 0, nil, nil
	}}
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-30)))
	if !errors.Is(res.Err, garmin.ErrUpstream) {
		t.Fatalf("Err = %v", res.Err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM raw_versions WHERE http_status >= 400 AND http_status != 404`).Scan(&n)
	if n != 0 {
		t.Errorf("error statuses stored as versions: %d", n)
	}
}

func TestRun_404LoggedAsNoData(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 1000, resp: func(path string, q url.Values) (int, []byte, error) {
		switch {
		case path == "/sleep-service/sleep/dailySleep" && q.Get("date") == "2026-12-08":
			return 404, nil, nil
		case path == "/sleep-service/sleep/dailySleep" && q.Get("date") == "2026-12-07":
			return 400, nil, &garmin.HTTPError{Method: "GET", Path: path, Status: 400}
		}
		return 0, nil, nil
	}}
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-2)))
	if res.Err != nil {
		t.Fatalf("Err = %v", res.Err)
	}
	if has, _ := db.Has("sleep", "2026-12-08"); !has {
		t.Error("404 must be archived as an empty version")
	}
	if has, _ := db.Has("sleep", "2026-12-07"); has {
		t.Error("400 must not be archived")
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM sync_errors WHERE endpoint='sleep' AND key='2026-12-07'`).Scan(&n)
	if n != 1 {
		t.Errorf("logged errors for the 400 = %d", n)
	}
	db.QueryRow(`SELECT COUNT(*) FROM sync_errors WHERE key='2026-12-08'`).Scan(&n)
	if n != 0 {
		t.Errorf("404 must not be logged as an error: %d", n)
	}
	if f.count("/hrv-service/hrv/2026-12-09") != 1 {
		t.Error("run must continue after a 4xx")
	}
}

func TestRun_LockPreventsConcurrent(t *testing.T) {
	db, p := newEnv(t)
	release, err := AcquireLock(p.Lock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeFetcher{budget: 10}
	res := Run(context.Background(), f, db, p, opts(today))
	if res.Err == nil || !strings.Contains(res.Err.Error(), "sync already running") {
		t.Fatalf("Err = %v", res.Err)
	}
	if f.used != 0 {
		t.Error("locked run must not send requests")
	}
	release()
	res = Run(context.Background(), f, db, p, opts(today))
	if res.Err != nil && !errors.Is(res.Err, garmin.ErrBudget) {
		t.Fatalf("after release: %v", res.Err)
	}
}

func TestRun_AfterSyncRunsUnderLock(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 1000}
	o := opts(today)
	called := false
	o.AfterSync = func(res *Result) {
		called = true
		if res.Requests != f.used {
			t.Errorf("AfterSync sees requests=%d, want %d", res.Requests, f.used)
		}
		if _, err := AcquireLock(p.Lock); !errors.Is(err, ErrLocked) {
			t.Errorf("lock not held during AfterSync: %v", err)
		}
		res.Err = errors.New("rebuild failed")
	}
	res := Run(context.Background(), f, db, p, o)
	if !called {
		t.Fatal("AfterSync not called")
	}
	if res.Err == nil || res.Err.Error() != "rebuild failed" {
		t.Errorf("AfterSync result change lost: %v", res.Err)
	}
	// Not called when the run never started.
	release, _ := AcquireLock(p.Lock)
	defer release()
	called = false
	Run(context.Background(), f, db, p, o)
	if called {
		t.Error("AfterSync called for a locked-out run")
	}
}

func TestRun_HistoryStartFromEarliestActivity(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 1000}
	o := Options{Today: today, Now: func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }}
	res := Run(context.Background(), f, db, p, o)
	if res.Err != nil || res.BudgetExhausted {
		t.Fatalf("res = %+v", res)
	}
	if v, ok, _ := db.Meta("history_start"); !ok || v != "2026-12-01" {
		t.Errorf("history_start = %q ok=%v", v, ok)
	}
	var sawSearch bool
	for _, c := range f.calls {
		if strings.HasPrefix(c, searchPath) && strings.Contains(c, "sortOrder=asc") {
			sawSearch = true
			if !strings.Contains(c, "limit=1&") {
				t.Errorf("search call = %s", c)
			}
		}
	}
	if !sawSearch {
		t.Fatal("no search call")
	}
	if f.count("calendarDate=2026-12-01") != 1 || f.count("calendarDate=2026-11-30") != 0 {
		t.Errorf("backfill bound wrong: %v", f.calls)
	}
	// Second run uses the stored value.
	f2 := &fakeFetcher{budget: 1000}
	Run(context.Background(), f2, db, p, o)
	if f2.count("sortOrder=asc") != 0 {
		t.Error("history start must not be looked up again")
	}
}

func TestRun_NoActivitiesFallsBackToFiveYears(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 1000000, resp: func(path string, _ url.Values) (int, []byte, error) {
		if path == searchPath {
			return 200, []byte("[]"), nil
		}
		return 0, nil, nil
	}}
	o := Options{Today: today, Now: func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }}
	// Stop early via budget; only the lower bound is of interest.
	f.budget = 400
	if res := Run(context.Background(), f, db, p, o); res.Err != nil || !res.BudgetExhausted {
		t.Fatalf("res = %+v", res)
	}
	if _, ok, _ := db.Meta("history_start"); ok {
		t.Error("fallback must not be persisted")
	}
	if f.count("/usersummary-service/v2/dailysummaries?endDate=2022-01-03&startDate=2021-12-09") != 1 {
		t.Errorf("calls: %v", f.calls)
	}
}

func TestRun_FillsGapAfterDowntime(t *testing.T) {
	db, p := newEnv(t)
	now := func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }
	f1 := &fakeFetcher{budget: 1000}
	o := Options{Since: &catalog.Date{Y: 2026, M: 12, D: 7}, Today: today, Now: now}
	if res := Run(context.Background(), f1, db, p, o); res.Err != nil {
		t.Fatal(res.Err)
	}
	// Ten days later: days 12-10..12-16 were missed (window is 12-17..12-19).
	late := today.AddDays(10)
	f2 := &fakeFetcher{budget: 1000}
	o2 := Options{Since: &catalog.Date{Y: 2026, M: 12, D: 17}, Today: late, Now: now}
	if res := Run(context.Background(), f2, db, p, o2); res.Err != nil {
		t.Fatal(res.Err)
	}
	for i := 1; i <= 10; i++ {
		d := today.AddDays(i).String()
		if f2.count("/hrv-service/hrv/"+d) != 1 {
			t.Errorf("hrv %s requested %d times", d, f2.count("/hrv-service/hrv/"+d))
		}
	}
	// The previous window (top-2..top) was fetched while those days were still
	// in progress: it is downloaded again even though the keys exist.
	for _, d := range []string{"2026-12-07", "2026-12-08", "2026-12-09"} {
		if f2.count("/hrv-service/hrv/"+d) != 1 {
			t.Errorf("hrv %s requested %d times, want 1", d, f2.count("/hrv-service/hrv/"+d))
		}
	}
	if f2.count("/hrv-service/hrv/2026-12-06") != 0 {
		t.Error("hrv 12-06 is older than the previous window and must not be requested")
	}
	if v, _, _ := db.Meta("last_incremental_top"); v != late.String() {
		t.Errorf("last_incremental_top = %q", v)
	}
}

func TestRun_GapSkipsDaysAlreadyArchived(t *testing.T) {
	db, p := newEnv(t)
	now := func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }
	f1 := &fakeFetcher{budget: 1000}
	if res := Run(context.Background(), f1, db, p, Options{Since: &catalog.Date{Y: 2026, M: 12, D: 7}, Today: today, Now: now}); res.Err != nil {
		t.Fatal(res.Err)
	}
	// A day inside the gap was archived by some other path (e.g. a backfill).
	if _, err := db.PutRaw("hrv", "2026-12-12", 200, []byte(`{"v":1}`), now()); err != nil {
		t.Fatal(err)
	}
	late := today.AddDays(10)
	f2 := &fakeFetcher{budget: 1000}
	if res := Run(context.Background(), f2, db, p, Options{Since: &catalog.Date{Y: 2026, M: 12, D: 17}, Today: late, Now: now}); res.Err != nil {
		t.Fatal(res.Err)
	}
	if n := f2.count("/hrv-service/hrv/2026-12-12"); n != 0 {
		t.Errorf("archived gap day re-requested %d times", n)
	}
	if n := f2.count("/hrv-service/hrv/2026-12-11"); n != 1 {
		t.Errorf("missing gap day requested %d times", n)
	}
}

func TestRun_InvalidJSONBodyIsLoggedAndRunContinues(t *testing.T) {
	db, p := newEnv(t)
	f := &fakeFetcher{budget: 100000, resp: func(path string, _ url.Values) (int, []byte, error) {
		if path == "/hrv-service/hrv/daily/2026-10-06/2026-11-05" {
			return 200, []byte(`{"truncated":`), nil
		}
		return 0, nil, nil
	}}
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-200)))
	if res.Err != nil {
		t.Fatalf("an invalid body must not halt the run: %v", res.Err)
	}
	if has, _ := db.Has("hrv_range", "2026-10-06..2026-11-05"); has {
		t.Error("invalid body must not be archived")
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM sync_errors WHERE endpoint='hrv_range' AND key='2026-10-06..2026-11-05'`).Scan(&n)
	if n != 1 {
		t.Errorf("logged errors = %d, want 1", n)
	}
	if f.count("/hrv-service/hrv/daily/2026-09-05/2026-10-05") != 1 {
		t.Error("run must continue with the next chunk")
	}
}

func TestRun_ArchiveErrorHaltsAndKeepsCursor(t *testing.T) {
	db, p := newEnv(t)
	// A real database failure (not a bad body) on one key.
	if _, err := db.Exec(`CREATE TRIGGER fail_put BEFORE INSERT ON raw_versions
		WHEN NEW.endpoint='hrv_range' AND NEW.key='2026-10-06..2026-11-05'
		BEGIN SELECT RAISE(ABORT, 'disk on fire'); END`); err != nil {
		t.Fatal(err)
	}
	f := &fakeFetcher{budget: 100000}
	res := Run(context.Background(), f, db, p, opts(today.AddDays(-200)))
	if res.Err == nil {
		t.Fatal("expected an error")
	}
	st, ok, _ := db.GetState("hrv_range")
	if !ok || st.Done || st.BackfillCursor != "2026-11-05" {
		t.Errorf("cursor must stay before the failed chunk: %+v ok=%v", st, ok)
	}
	if f.count("/hrv-service/hrv/daily/2026-09-05") != 0 {
		t.Error("run continued after the archive error")
	}
}
