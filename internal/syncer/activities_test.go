package syncer

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/catalog"
	"github.com/kosmosoid/garmin-archive-mcp/internal/garmin"
)

// actServer is a fake Garmin activity list: newest first.
type actServer struct {
	fakeFetcher
	acts  []string // search entries (JSON objects), newest first
	fit   map[string][]byte
	gone  map[string]bool // ids whose detail returns 404
	fitEr map[string]error
}

func newActServer(ids ...int) *actServer {
	s := &actServer{fit: map[string][]byte{}, gone: map[string]bool{}, fitEr: map[string]error{}}
	for _, id := range ids {
		s.acts = append(s.acts, entry(id, fmt.Sprintf("run %d", id)))
	}
	s.budget = 100000
	s.resp = s.answer
	return s
}

func entry(id int, name string) string {
	return fmt.Sprintf(`{"activityId":%d,"activityName":%q,"description":"","activityType":{"typeKey":"running"},"distance":5000,"duration":1800}`, id, name)
}

func detail(id int, name string) string {
	return fmt.Sprintf(`{"activityId":%d,"activityName":%q,"activityTypeDTO":{"typeKey":"running"},"summaryDTO":{"distance":5000,"duration":1800}}`, id, name)
}

func (s *actServer) answer(path string, q url.Values) (int, []byte, error) {
	switch {
	case path == searchPath && q.Get("sortOrder") == "desc":
		var start, limit int
		fmt.Sscan(q.Get("start"), &start)
		fmt.Sscan(q.Get("limit"), &limit)
		if start > len(s.acts) {
			start = len(s.acts)
		}
		end := min(start+limit, len(s.acts))
		return 200, []byte("[" + strings.Join(s.acts[start:end], ",") + "]"), nil
	case strings.HasPrefix(path, "/activity-service/activity/") && strings.HasSuffix(path, "/workouts"):
		return 200, []byte("[]"), nil
	case strings.HasPrefix(path, "/activity-service/activity/"):
		id := strings.TrimPrefix(path, "/activity-service/activity/")
		if s.gone[id] {
			return 404, nil, nil
		}
		var n int
		fmt.Sscan(id, &n)
		return 200, []byte(detail(n, "run "+id)), nil
	}
	return 0, nil, nil
}

// Download charges the request budget like the real client does.
func (s *actServer) Download(_ context.Context, path string) ([]byte, error) {
	if s.used >= s.budget {
		return nil, garmin.ErrBudget
	}
	s.used++
	s.calls = append(s.calls, path)
	id := strings.TrimPrefix(path, "/download-service/files/activity/")
	if err := s.fitEr[id]; err != nil {
		return nil, err
	}
	return s.fit[id], nil
}

func TestActivities_StopsAtFirstKnownPage(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	ids := make([]int, 250)
	for i := range ids {
		ids[i] = 1000 - i
	}
	s := newActServer(ids...)
	o := opts(today)
	o.Reconcile = false
	if err := syncActivities(context.Background(), s, db, p, o); err != nil {
		t.Fatal(err)
	}
	if n := s.count("/activity-service/activity/"); n != 500 { // details + workouts
		t.Fatalf("detail+workout calls = %d", n)
	}
	// 10 new activities appear; page 0 holds them, page 1 is all known.
	newIDs := make([]int, 0, 260)
	for i := 0; i < 10; i++ {
		newIDs = append(newIDs, 2000-i)
	}
	s2 := newActServer(append(newIDs, ids...)...)
	if err := syncActivities(context.Background(), s2, db, p, later(o, 1)); err != nil {
		t.Fatal(err)
	}
	if got := s2.count("sortOrder=desc"); got != 2 {
		t.Errorf("search pages = %d, want 2 (new page + first known page): %v", got, s2.calls)
	}
	if n := s2.count("/activity-service/activity/"); n != 20 {
		t.Errorf("detail+workout calls = %d, want 20", n)
	}
	if ok, _ := db.Has("activity", "2000"); !ok {
		t.Error("new activity not archived")
	}
}

func TestActivities_FITVersionedNotOverwritten(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	os.MkdirAll(p.FITDir, 0o700)
	old := filepath.Join(p.FITDir, "7.zip")
	os.WriteFile(old, []byte("old"), 0o600)
	s := newActServer(7, 8)
	s.fit["7"] = []byte("new")
	s.fit["8"] = []byte("eight")
	if err := syncActivities(context.Background(), s, db, p, opts(today)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(old); string(b) != "old" {
		t.Errorf("existing FIT overwritten: %q", b)
	}
	versioned := filepath.Join(p.FITDir, "7.20261209T120000.zip")
	b, err := os.ReadFile(versioned)
	if err != nil || string(b) != "new" {
		t.Fatalf("versioned FIT: %q %v", b, err)
	}
	if fi, _ := os.Stat(versioned); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(filepath.Join(p.FITDir, "8.zip")); string(b) != "eight" {
		t.Errorf("8.zip = %q", b)
	}
	ents, _ := os.ReadDir(p.FITDir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("temp file left: %s", e.Name())
		}
	}
}

func TestActivities_NoFITDoesNotFail(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(1, 2, 3)
	s.fit["1"] = []byte("one")
	s.fitEr["2"] = &garmin.HTTPError{Method: "GET", Path: "/download-service/files/activity/2", Status: 404}
	// activity 3: empty body
	if err := syncActivities(context.Background(), s, db, p, opts(today)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"1", "2", "3"} {
		if ok, _ := db.Has("activity", id); !ok {
			t.Errorf("activity %s not archived", id)
		}
	}
	if _, err := os.Stat(filepath.Join(p.FITDir, "2.zip")); err == nil {
		t.Error("2.zip must not exist")
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sync_errors WHERE endpoint='activity_fit'`).Scan(&n); err != nil || n != 2 {
		t.Errorf("fit errors logged = %d (%v)", n, err)
	}
}

func TestActivities_AuthErrorOnFITHalts(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(1)
	s.fitEr["1"] = &garmin.HTTPError{Method: "GET", Path: "x", Status: 401}
	err := syncActivities(context.Background(), s, db, p, opts(today))
	if !errors.Is(err, garmin.ErrAuth) {
		t.Fatalf("err = %v", err)
	}
	if ok, _ := db.Has("activity", "1"); ok {
		t.Error("activity must not be marked known after a halted run")
	}
}

// later returns o with its clock set min minutes after the default test time,
// so that runs sharing a database never archive at the same instant.
func later(o Options, min int) Options {
	o.Now = func() time.Time { return time.Date(2026, 12, 9, 12, min, 0, 0, time.UTC) }
	return o
}

func reconcileOpts(min int) Options {
	o := later(opts(today), min)
	o.Reconcile = true
	return o
}

func TestReconcile_TombstoneCountsAsChange(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	if err := syncActivities(context.Background(), newActServer(2, 1), db, p, opts(today)); err != nil {
		t.Fatal(err)
	}
	// Activity 2 disappears. The first reconcile cannot confirm it (403), so
	// it only archives the new search page.
	confirm := 403
	s2 := newActServer(1)
	inner := s2.resp
	s2.resp = func(path string, q url.Values) (int, []byte, error) {
		if path == "/activity-service/activity/2" {
			return 0, nil, &garmin.HTTPError{Method: "GET", Path: path, Status: confirm}
		}
		return inner(path, q)
	}
	r := &runner{f: s2, db: db, o: reconcileOpts(1)}
	r.activities(context.Background(), p)
	if r.res.Err != nil {
		t.Fatal(r.res.Err)
	}
	// Second reconcile: same list, the confirming request now answers 404 (as
	// an HTTPError, like the real client). Only the tombstone is new.
	confirm = 404
	r = &runner{f: s2, db: db, o: reconcileOpts(2)}
	r.activities(context.Background(), p)
	if r.res.Err != nil {
		t.Fatal(r.res.Err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM activity_tombstones WHERE id='2'`).Scan(&n)
	if n != 1 {
		t.Fatalf("tombstones = %d", n)
	}
	if r.res.Changed != 1 {
		t.Errorf("changed = %d, want 1: a new tombstone must trigger a rebuild", r.res.Changed)
	}
}

func TestReconcile_ClearedTombstoneCountsAsChange(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	if err := syncActivities(context.Background(), newActServer(2, 1), db, p, opts(today)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO activity_tombstones(id, deleted_in_garmin_at) VALUES('2','2026-12-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	r := &runner{f: newActServer(2, 1), db: db, o: reconcileOpts(1)}
	r.activities(context.Background(), p)
	if r.res.Err != nil {
		t.Fatal(r.res.Err)
	}
	if r.res.Changed != 1 {
		t.Errorf("changed = %d, want 1: a cleared tombstone must trigger a rebuild", r.res.Changed)
	}
}

func TestReconcile_MarksDeleted(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(3, 2, 1)
	for _, id := range []string{"1", "2", "3"} {
		s.fit[id] = []byte("fit" + id)
	}
	if err := syncActivities(context.Background(), s, db, p, opts(today)); err != nil {
		t.Fatal(err)
	}
	// Activity 2 disappears from Garmin.
	s2 := newActServer(3, 1)
	s2.gone["2"] = true
	if err := syncActivities(context.Background(), s2, db, p, reconcileOpts(1)); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := db.QueryRow(`SELECT id FROM activity_tombstones`).Scan(&id); err != nil || id != "2" {
		t.Fatalf("tombstone = %q %v", id, err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM activity_tombstones`).Scan(&n)
	if n != 1 {
		t.Errorf("tombstones = %d", n)
	}
	var body string
	if err := db.QueryRow(`SELECT body_json FROM raw_latest_nonempty WHERE endpoint='activity' AND key='2'`).Scan(&body); err != nil || body == "" {
		t.Errorf("raw activity 2 lost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(p.FITDir, "2.zip")); err != nil {
		t.Errorf("FIT 2 lost: %v", err)
	}
	if v, ok, _ := db.Meta("last_reconcile"); !ok || v != "2026-12-09T12:01:00Z" {
		t.Errorf("last_reconcile = %q", v)
	}
	// Not due again within 7 days, due after.
	s3 := newActServer(3, 1)
	o := later(opts(today), 2)
	if err := syncActivities(context.Background(), s3, db, p, o); err != nil {
		t.Fatal(err)
	}
	if got := s3.count("sortOrder=desc"); got != 1 {
		t.Errorf("search pages without reconcile = %d", got)
	}
	s4 := newActServer(3, 1)
	o.Now = func() time.Time { return time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC) }
	if err := syncActivities(context.Background(), s4, db, p, o); err != nil {
		t.Fatal(err)
	}
	if got := s4.count("sortOrder=desc"); got != 1 { // the page is shared with the new pass
		t.Errorf("search pages with due reconcile = %d", got)
	}
	if v, _, _ := db.Meta("last_reconcile"); v != "2026-12-17T00:00:00Z" {
		t.Errorf("reconcile did not run when due: last_reconcile = %q", v)
	}
}

func TestReconcile_KeepsActivityThatIsStillThere(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(2, 1)
	if err := syncActivities(context.Background(), s, db, p, opts(today)); err != nil {
		t.Fatal(err)
	}
	// The list omits 1 (e.g. list shifted) but its detail still exists.
	s2 := newActServer(2)
	if err := syncActivities(context.Background(), s2, db, p, reconcileOpts(1)); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM activity_tombstones`).Scan(&n)
	if n != 0 {
		t.Errorf("tombstones = %d, want 0", n)
	}
}

func TestReconcile_RefetchesEdited(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(2, 1)
	if err := syncActivities(context.Background(), s, db, p, opts(today)); err != nil {
		t.Fatal(err)
	}
	// Activity 1 is renamed in Garmin; 2 is unchanged.
	s2 := newActServer(2, 1)
	s2.acts[1] = entry(1, "morning jog")
	s2.resp = func(path string, q url.Values) (int, []byte, error) {
		if path == "/activity-service/activity/1" {
			return 200, []byte(detail(1, "morning jog")), nil
		}
		return s2.answer(path, q)
	}
	if err := syncActivities(context.Background(), s2, db, p, reconcileOpts(1)); err != nil {
		t.Fatal(err)
	}
	if got := s2.count("/activity-service/activity/1"); got != 2 { // details + workouts
		t.Errorf("activity 1 calls = %d: %v", got, s2.calls)
	}
	if got := s2.count("/activity-service/activity/2"); got != 0 {
		t.Errorf("unchanged activity refetched: %v", s2.calls)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM raw_versions WHERE endpoint='activity' AND key='1'`).Scan(&n)
	if n != 2 {
		t.Errorf("versions of activity 1 = %d, want 2", n)
	}
}

func TestActivities_BackfillResumesAfterBudget(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	ids := make([]int, 150)
	for i := range ids {
		ids[i] = 500 - i
	}
	s := newActServer(ids...)
	// Page 0 (1 search + 100 x workouts, FIT, details) fits; page 1 does not.
	s.budget = 1 + 300 + 1 + 10
	err := syncActivities(context.Background(), s, db, p, opts(today))
	if !errors.Is(err, garmin.ErrBudget) {
		t.Fatalf("err = %v", err)
	}
	st, ok, _ := db.GetState("activities")
	if !ok || st.Done || st.BackfillCursor != "100" {
		t.Fatalf("state = %+v", st)
	}
	s2 := newActServer(ids...)
	if err := syncActivities(context.Background(), s2, db, p, later(opts(today), 1)); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := db.GetState("activities"); !st.Done {
		t.Errorf("not done: %+v", st)
	}
	for _, id := range ids {
		if ok, _ := db.Has("activity", fmt.Sprint(id)); !ok {
			t.Fatalf("activity %d missing", id)
		}
	}
}

func TestReconcile_ConfirmGet403DoesNotStall(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(3, 2, 1)
	if err := syncActivities(context.Background(), s, db, p, opts(today)); err != nil {
		t.Fatal(err)
	}
	// Activity 2 vanishes from the list and the confirming GET answers 403.
	s2 := newActServer(3, 1)
	s2.resp = func(path string, q url.Values) (int, []byte, error) {
		if path == "/activity-service/activity/2" {
			return 0, nil, &garmin.HTTPError{Method: "GET", Path: path, Status: 403}
		}
		return s2.answer(path, q)
	}
	o := opts(today.AddDays(-10))
	o.Reconcile = true
	o = later(o, 1)
	res := Run(context.Background(), s2, db, p, o)
	if res.Err != nil || res.BudgetExhausted {
		t.Fatalf("run stalled: %+v", res)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM activity_tombstones`).Scan(&n)
	if n != 0 {
		t.Errorf("tombstones = %d, want 0", n)
	}
	if v, _, _ := db.Meta("last_reconcile"); v != "2026-12-09T12:01:00Z" {
		t.Errorf("reconcile not marked done: %q", v)
	}
	if rs, ok, _ := db.GetState("reconcile"); !ok || !rs.Done {
		t.Errorf("reconcile state = %+v", rs)
	}
	if bs, ok, _ := db.GetState("hrv_range"); !ok || !bs.Done {
		t.Errorf("backfill did not run after reconcile: %+v", bs)
	}
	db.QueryRow(`SELECT COUNT(*) FROM sync_errors WHERE endpoint='activity' AND key='2'`).Scan(&n)
	if n != 1 {
		t.Errorf("logged errors = %d, want 1", n)
	}
}

func TestReconcile_SkippedAfterFailedSearchPage(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(2, 1)
	s.resp = func(path string, q url.Values) (int, []byte, error) {
		if path == searchPath && q.Get("sortOrder") == "desc" {
			return 400, nil, nil
		}
		return s.answer(path, q)
	}
	if err := syncActivities(context.Background(), s, db, p, reconcileOpts(0)); err != nil {
		t.Fatal(err)
	}
	if s.count("sortOrder=desc") != 1 {
		t.Errorf("reconcile fetched search pages after a failure: %v", s.calls)
	}
	if _, ok, _ := db.Meta("last_reconcile"); ok {
		t.Error("reconcile must not complete on a partial list")
	}
}

func fitDownloads(s *actServer, id string) int {
	n := 0
	for _, c := range s.calls {
		if c == "/download-service/files/activity/"+id {
			n++
		}
	}
	return n
}

func TestActivities_FITCatchUpRetriesMissing(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(1)
	s.fit["1"] = []byte("one")
	s.fitEr["1"] = &garmin.HTTPError{Method: "GET", Path: "x", Status: 406}
	if err := syncActivities(context.Background(), s, db, p, later(opts(today), 1)); err != nil {
		t.Fatal(err)
	}
	if n := fitDownloads(s, "1"); n != 1 {
		t.Fatalf("downloads in first run = %d, want 1 (no same-run retry)", n)
	}
	delete(s.fitEr, "1")
	if err := syncActivities(context.Background(), s, db, p, later(opts(today), 2)); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(p.FITDir, "1.zip")); err != nil || string(b) != "one" {
		t.Fatalf("1.zip after catch-up = %q, %v", b, err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM fit_download_attempts`).Scan(&n)
	if n != 0 {
		t.Errorf("attempt rows after success = %d, want 0", n)
	}
}

func TestActivities_FITCatchUpGivesUpAfterThreeAttempts(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(1)
	s.fitEr["1"] = &garmin.HTTPError{Method: "GET", Path: "x", Status: 404}
	for run := 1; run <= 5; run++ {
		if err := syncActivities(context.Background(), s, db, p, later(opts(today), run)); err != nil {
			t.Fatal(err)
		}
	}
	if n := fitDownloads(s, "1"); n != 3 {
		t.Errorf("downloads over 5 runs = %d, want 3", n)
	}
}

func TestActivities_FITCatchUpSkipsTombstoned(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(1)
	s.fitEr["1"] = &garmin.HTTPError{Method: "GET", Path: "x", Status: 404}
	if err := syncActivities(context.Background(), s, db, p, later(opts(today), 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO activity_tombstones(id, deleted_in_garmin_at) VALUES('1','2026-12-09T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := syncActivities(context.Background(), s, db, p, later(opts(today), 2)); err != nil {
		t.Fatal(err)
	}
	if n := fitDownloads(s, "1"); n != 1 {
		t.Errorf("downloads = %d, want 1 (tombstoned activity not retried)", n)
	}
}

// datedServer returns n activities, one per day, newest (2026-12-09) first.
func datedServer(n int) *actServer {
	s := newActServer()
	day := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		id := 5000 - i
		s.acts = append(s.acts, fmt.Sprintf(`{"activityId":%d,"activityName":"run","activityType":{"typeKey":"running"},"distance":5000,"duration":1800,"startTimeLocal":%q}`,
			id, day.AddDate(0, 0, -i).Format("2006-01-02 15:04:05")))
	}
	return s
}

func searchStarts(s *actServer) []string {
	var out []string
	for _, c := range s.calls {
		if strings.Contains(c, "sortOrder=desc") {
			out = append(out, c)
		}
	}
	return out
}

func TestActivities_PagingStopsAtLowerBound(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := datedServer(350)
	r := &runner{f: s, db: db, o: later(opts(today), 1)}
	lower, _ := catalog.ParseDate("2026-11-20")
	if !r.newAndBackfill(context.Background(), p, false, lower) {
		t.Fatal(r.res.Err)
	}
	if got := len(searchStarts(s)); got != 1 {
		t.Errorf("search pages = %d, want 1 (page 0 already reaches the bound)", got)
	}
	st, _, _ := db.GetState("activities")
	if st.Done {
		t.Error("backfill must not be marked done when stopped by the bound")
	}

	// A later deep pass with an older bound continues from the cursor.
	s.calls = nil
	r2 := &runner{f: s, db: db, o: later(opts(today), 2)}
	older, _ := catalog.ParseDate("2026-07-01")
	if !r2.newAndBackfill(context.Background(), p, true, older) {
		t.Fatal(r2.res.Err)
	}
	calls := searchStarts(s)
	if len(calls) != 2 || !strings.Contains(calls[1], "start=100") {
		t.Errorf("deep pass search calls = %v, want start=0 (known page), then 100 which reaches the bound", calls)
	}
	if ok, _ := db.Has("activity", "4750"); ok {
		t.Error("activity beyond the bound page must not be fetched") // id 4750 is on page 300
	}
}

func TestRun_RecentFITCatchUpRunsBeforeWellnessBackfill(t *testing.T) {
	db, p := newEnv(t)
	p.FITDir = filepath.Join(p.DataDir, "fit")
	s := newActServer(1)
	s.fit["1"] = []byte("one")
	s.fitEr["1"] = &garmin.HTTPError{Method: "GET", Path: "x", Status: 406}
	if err := syncActivities(context.Background(), s, db, p, later(opts(today), 1)); err != nil {
		t.Fatal(err)
	}
	delete(s.fitEr, "1")
	// A five-year wellness backfill uses up the budget long before the deep
	// activity pass; the FIT file must still be fetched.
	s.calls, s.used, s.budget = nil, 0, 300
	o := later(opts(today.AddDays(-5*365)), 2)
	res := Run(context.Background(), s, db, p, o)
	if !res.BudgetExhausted {
		t.Fatalf("res = %+v, want the budget used up by the backfill", res)
	}
	if b, err := os.ReadFile(filepath.Join(p.FITDir, "1.zip")); err != nil || string(b) != "one" {
		t.Fatalf("1.zip = %q, %v", b, err)
	}
}
