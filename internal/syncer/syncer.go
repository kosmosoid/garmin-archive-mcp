// Package syncer downloads Garmin data into the raw archive: an incremental
// pass over recent days followed by a resumable backfill of older history.
package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/catalog"
	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/garmin"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

const (
	// refetchDays is how many days (today included) the incremental pass re-downloads.
	refetchDays = 3
	// fallbackYears bounds the backfill when no activity gives a history start.
	fallbackYears = 5

	metaHistoryStart   = "history_start"
	metaIncrementalTop = "last_incremental_top"
	activitySearch     = "/activitylist-service/activities/search/activities"
)

// Fetcher is the part of garmin.Client the syncer needs.
type Fetcher interface {
	Get(ctx context.Context, path string, q url.Values) (int, []byte, error)
	Download(ctx context.Context, path string) ([]byte, error)
	Used() int
}

// Options tunes one sync run.
type Options struct {
	// Since overrides the lower bound of the backfill (not persisted).
	Since *catalog.Date
	// Full ignores backfill cursors and re-downloads keys that already exist.
	Full bool
	// Reconcile asks the activity sync to verify the whole activity list.
	Reconcile bool
	// Today is the current date in the profile time zone; zero means derive it.
	Today catalog.Date
	// Now returns the current time; nil means time.Now.
	Now func() time.Time
	// BeforeSync, if set, is called once the run lock is held and before any
	// request is made; an error aborts the run.
	BeforeSync func() error
	// Checkpoint, if set, is called while the lock is held each time a part of
	// the recent data is complete: after the last days and after the recent
	// activities, before the long history backfill.
	Checkpoint func()
	// AfterSync, if set, is called with the run's result while the lock is
	// still held (e.g. to rebuild derived tables); it may update the result.
	AfterSync func(res *Result)
}

// Result summarises a run.
type Result struct {
	Requests        int
	Changed         int
	BudgetExhausted bool
	Err             error
}

type runner struct {
	f    Fetcher
	db   *store.DB
	o    Options
	res  Result
	halt bool
	// pages caches this run's parsed activity search pages by offset.
	pages map[int]searchResult
	// searchFailed is set when the new-activity pass could not read a search page.
	searchFailed bool
	// soft5xx makes fail() log an HTTP 5xx instead of halting; got5xx records it.
	soft5xx, got5xx bool
	// skips counts consecutive history chunks given up on in this run.
	skips int
	// fitTried holds the activities whose FIT download was attempted in this run.
	fitTried map[string]bool
}

// Run performs one sync: static endpoints, incremental window, activities,
// then backfill. It holds an exclusive lock on p.Lock for its duration.
func Run(ctx context.Context, f Fetcher, db *store.DB, p config.Paths, o Options) Result {
	if o.Now == nil {
		o.Now = time.Now
	}
	release, err := AcquireLock(p.Lock)
	if err != nil {
		return Result{Err: err}
	}
	defer release()
	if o.BeforeSync != nil {
		if err := o.BeforeSync(); err != nil {
			return Result{Err: err}
		}
	}

	r := &runner{f: f, db: db, o: o}
	start := f.Used()
	r.run(ctx, p)
	r.res.Requests = f.Used() - start
	if o.AfterSync != nil {
		o.AfterSync(&r.res)
	}
	return r.res
}

func (r *runner) run(ctx context.Context, p config.Paths) {
	// (1) static endpoints
	for _, e := range catalog.All {
		if e.Kind != catalog.Static {
			continue
		}
		path, q := e.Request(catalog.Date{}, catalog.Date{})
		if !r.fetch(ctx, e.Name, e.RawKey(catalog.Date{}, catalog.Date{}), path, q) {
			return
		}
	}
	if r.o.Today.Y == 0 {
		r.o.Today = r.today()
	}
	today := r.o.Today
	wh, ok := r.womensHealth(ctx)
	if !ok {
		return
	}
	synced := func(e catalog.Endpoint) bool { return e.Kind != catalog.Static && (wh || !e.WomensHealth) }

	// (2) incremental: the last days are always re-downloaded. After downtime
	// the previous run's window (top-2..top) is downloaded again, because those
	// days were still in progress when it was fetched; the days between it and
	// the current window (top+1..from-1) are filled in, skipping existing keys.
	from := today.AddDays(-(refetchDays - 1))
	var prevFrom, prevTo, gapFrom catalog.Date
	hasPrev := false
	if v, ok, err := r.db.Meta(metaIncrementalTop); err == nil && ok {
		if top, err := catalog.ParseDate(v); err == nil && top.AddDays(-(refetchDays - 1)).Before(from) {
			hasPrev = true
			prevFrom, prevTo, gapFrom = top.AddDays(-(refetchDays - 1)), top, top.AddDays(1)
			if !prevTo.Before(from) {
				prevTo = from.AddDays(-1)
			}
		}
	}
	for _, e := range catalog.All {
		if !synced(e) {
			continue
		}
		ok, failed := r.soft(func() bool {
			stop := func() bool { return r.halt || r.got5xx }
			if hasPrev {
				for _, c := range catalog.Chunks(e, prevFrom, prevTo) {
					if !r.fetchChunk(ctx, e, c) || stop() {
						return !r.halt
					}
				}
				for _, c := range catalog.Chunks(e, gapFrom, from.AddDays(-1)) {
					if !r.backfillChunk(ctx, e, c) || stop() {
						return !r.halt
					}
				}
			}
			for _, c := range catalog.Chunks(e, from, today) {
				if !r.fetchChunk(ctx, e, c) || stop() {
					return !r.halt
				}
			}
			return true
		})
		if !ok || !r.recentOutcome(failed) {
			return
		}
	}
	r.skips = 0
	if err := r.db.SetMeta(metaIncrementalTop, today.String()); err != nil {
		r.res.Err, r.halt = err, true
		return
	}
	r.checkpoint()

	// (3) new activities of the last weeks; the deep history pass comes last so
	// that it cannot starve the wellness backfill.
	if !r.newAndBackfill(ctx, p, false, today.AddDays(-recentActivityDays)) {
		return
	}
	// Missing FIT files of the newest activities, so that they do not wait
	// behind a long wellness backfill.
	if !r.fitCatchUp(ctx, p, recentFITCatchUp) {
		return
	}
	r.checkpoint()

	// (4) backfill
	lower, ok := r.historyStart(ctx)
	if !ok {
		return
	}
	for _, kind := range []catalog.Kind{catalog.Ranged, catalog.Daily} {
		for _, e := range catalog.All {
			if e.Kind != kind || !synced(e) {
				continue
			}
			if !r.backfill(ctx, e, lower) {
				return
			}
		}
	}

	// (5) activity history down to the same bound, FIT retries, reconcile
	r.deepActivities(ctx, p, lower)
}

func (r *runner) checkpoint() {
	if r.o.Checkpoint != nil {
		r.o.Checkpoint()
	}
}

// recentActivityDays bounds the new-activity pass that runs before the wellness backfill.
const recentActivityDays = 30

// recentFITCatchUp is how many of the newest activities get a FIT retry before
// the wellness backfill; the rest wait for the deep pass.
const recentFITCatchUp = 20

// today returns the current date in the profile time zone (time.Local if unknown).
func (r *runner) today() catalog.Date {
	loc := time.Local
	for row, err := range r.db.LatestRaw("profile") {
		if err == nil {
			var pr struct {
				TimeZone string `json:"timeZone"`
			}
			if json.Unmarshal(row.Body, &pr) == nil && pr.TimeZone != "" {
				if l, err := time.LoadLocation(pr.TimeZone); err == nil {
					loc = l
				}
			}
		}
		break
	}
	d, _ := catalog.ParseDate(r.o.Now().In(loc).Format("2006-01-02"))
	return d
}

// historyStart returns the lower bound of the backfill: --since, the stored
// meta value, the earliest activity (stored), or today minus five years.
// ok is false if the run was halted.
func (r *runner) historyStart(ctx context.Context) (catalog.Date, bool) {
	if r.o.Since != nil {
		return *r.o.Since, true
	}
	if v, ok, err := r.db.Meta(metaHistoryStart); err == nil && ok {
		if d, err := catalog.ParseDate(v); err == nil {
			return d, true
		}
	}
	ft := time.Date(r.o.Today.Y, r.o.Today.M, r.o.Today.D, 0, 0, 0, 0, time.UTC).AddDate(-fallbackYears, 0, 0)
	fallback, _ := catalog.ParseDate(ft.Format("2006-01-02"))
	status, body, err := r.f.Get(ctx, activitySearch, url.Values{
		"start": {"0"}, "limit": {"1"}, "sortOrder": {"asc"},
	})
	if err != nil {
		r.fail("activities", "history_start", err)
		return fallback, !r.halt
	}
	if status != 200 {
		return fallback, true
	}
	var acts []struct {
		StartTimeLocal string `json:"startTimeLocal"`
	}
	if json.Unmarshal(body, &acts) != nil || len(acts) == 0 || len(acts[0].StartTimeLocal) < 10 {
		return fallback, true
	}
	d, err := catalog.ParseDate(acts[0].StartTimeLocal[:10])
	if err != nil {
		return fallback, true
	}
	if err := r.db.SetMeta(metaHistoryStart, d.String()); err != nil {
		r.res.Err = err
		r.halt = true
		return d, false
	}
	return d, true
}

// backfill walks endpoint e from its cursor towards lower, newest chunk first,
// saving the cursor after every chunk. It returns false if the run was halted.
func (r *runner) backfill(ctx context.Context, e catalog.Endpoint, lower catalog.Date) bool {
	if !r.retryQueued(ctx, e) {
		return false
	}
	cursor := r.o.Today.AddDays(-refetchDays)
	st, ok, err := r.db.GetState(e.Name)
	if err != nil {
		r.res.Err, r.halt = err, true
		return false
	}
	if ok && !r.o.Full {
		if c, err := catalog.ParseDate(st.BackfillCursor); err == nil {
			cursor = c
		}
		if st.Done {
			// Reopen only if the lower bound moved further back.
			old, err := catalog.ParseDate(st.OldestDate)
			if err != nil || !lower.Before(old) {
				return true
			}
			cursor = old.AddDays(-1)
		}
	} else {
		st = store.State{}
	}
	st.Done = false
	for _, c := range catalog.Chunks(e, lower, cursor) {
		if !r.historyChunk(ctx, e, c) {
			return false
		}
		st.BackfillCursor = c[0].AddDays(-1).String()
		if st.OldestDate == "" || c[0].String() < st.OldestDate {
			st.OldestDate = c[0].String()
		}
		st.UpdatedAt = r.o.Now()
		if err := r.db.SetState(e.Name, st); err != nil {
			r.res.Err, r.halt = err, true
			return false
		}
	}
	st.Done = true
	if st.BackfillCursor == "" {
		st.BackfillCursor = cursor.String()
	}
	st.UpdatedAt = r.o.Now()
	if err := r.db.SetState(e.Name, st); err != nil {
		r.res.Err, r.halt = err, true
		return false
	}
	return true
}

// backfillChunk fetches a chunk unless a version of its key already exists.
func (r *runner) backfillChunk(ctx context.Context, e catalog.Endpoint, c [2]catalog.Date) bool {
	has, err := r.db.Has(e.Name, e.RawKey(c[0], c[1]))
	if err != nil {
		r.res.Err, r.halt = err, true
		return false
	}
	return has || r.fetchChunk(ctx, e, c)
}

func (r *runner) fetchChunk(ctx context.Context, e catalog.Endpoint, c [2]catalog.Date) bool {
	path, q := e.Request(c[0], c[1])
	return r.fetch(ctx, e.Name, e.RawKey(c[0], c[1]), path, q)
}

// fetch downloads one key and archives it. It returns false if the run must stop.
func (r *runner) fetch(ctx context.Context, endpoint, key, path string, q url.Values) bool {
	_, _, ok := r.fetchBody(ctx, endpoint, key, path, q)
	return ok
}

// fetchBody is fetch that also returns the HTTP status and body. status is 0
// when the request failed (the error was routed through fail). ok is false if
// the run must stop.
func (r *runner) fetchBody(ctx context.Context, endpoint, key, path string, q url.Values) (status int, body []byte, ok bool) {
	if r.halt {
		return 0, nil, false
	}
	status, body, err := r.f.Get(ctx, path, q)
	if err != nil {
		r.fail(endpoint, key, err)
		return 0, nil, !r.halt
	}
	switch status {
	case 200, 204, 404: // 204 and 404 mean "no data" and are archived as empty versions
		changed, err := r.db.PutRaw(endpoint, key, status, body, r.o.Now())
		switch {
		case errors.Is(err, store.ErrInvalidBody):
			// A per-key problem (truncated or garbled body): logged like a bad
			// 4xx; the key stays missing and is retried by later passes.
			r.logError(endpoint, key, fmt.Sprintf("GET %s: %v", path, err))
			return 0, nil, !r.halt
		case err != nil:
			// A database failure: stop so the backfill cursor does not skip the key.
			r.res.Err, r.halt = fmt.Errorf("archive %s/%s: %w", endpoint, key, err), true
		case changed:
			r.res.Changed++
		}
	default:
		r.logError(endpoint, key, fmt.Sprintf("GET %s: unexpected HTTP %d", path, status))
	}
	return status, body, !r.halt
}

// fail routes an error: budget exhaustion and auth/upstream/context errors end
// the run, other HTTP errors are logged and the run continues.
func (r *runner) fail(endpoint, key string, err error) {
	var he *garmin.HTTPError
	switch {
	case errors.Is(err, garmin.ErrBudget):
		r.res.BudgetExhausted = true
		r.halt = true
	case r.soft5xx && errors.As(err, &he) && he.Status >= 500:
		r.got5xx = true
		r.logError(endpoint, key, err.Error())
	case errors.Is(err, garmin.ErrAuth), errors.Is(err, garmin.ErrUpstream), !errors.As(err, &he):
		r.res.Err = err
		r.halt = true
	default:
		r.logError(endpoint, key, err.Error())
	}
}

func (r *runner) logError(endpoint, key, msg string) {
	if err := r.db.LogError(endpoint, key, msg); err != nil {
		r.res.Err = err
		r.halt = true
	}
}

// Limits for history chunks that fail with HTTP 5xx.
const (
	splitDays           = 31 // a failing longer range is retried in pieces of this size
	maxConsecutiveSkips = 3  // this many skipped chunks in a row look like an outage: halt
	maxChunkAttempts    = 3  // a queued chunk is given up after this many failed tries
)

// historyChunk downloads one backfill chunk. A chunk longer than splitDays that
// fails with HTTP 5xx is split; a short one is queued in backfill_retry and
// skipped, unless maxConsecutiveSkips chunks in a row were skipped, which
// halts the run. It returns false if the run halted.
func (r *runner) historyChunk(ctx context.Context, e catalog.Endpoint, c [2]catalog.Date) bool {
	ok, failed := r.soft(func() bool {
		if r.o.Full {
			return r.fetchChunk(ctx, e, c)
		}
		return r.backfillChunk(ctx, e, c)
	})
	if !ok {
		return false
	}
	if !failed {
		r.skips = 0
		return true
	}
	if days(c) > splitDays {
		for from := c[0]; !c[1].Before(from); from = from.AddDays(splitDays) {
			to := from.AddDays(splitDays - 1)
			if c[1].Before(to) {
				to = c[1]
			}
			if !r.historyChunk(ctx, e, [2]catalog.Date{from, to}) {
				return false
			}
		}
		return true
	}
	if err := r.queueRetry(e.Name, c, 1); err != nil {
		r.res.Err, r.halt = err, true
		return false
	}
	r.skips++
	if r.skips >= maxConsecutiveSkips {
		r.res.Err = fmt.Errorf("%w: %d history chunks in a row failed with HTTP 5xx", garmin.ErrUpstream, r.skips)
		r.halt = true
		return false
	}
	return true
}

// recentOutcome counts endpoints of the incremental window that failed with
// HTTP 5xx. Such an endpoint is logged and skipped for this run: Garmin can fail
// one endpoint for hours (nutrition, 2026-12-13), and halting on it would stop
// every endpoint after it. The window is downloaded again by the next runs.
// maxConsecutiveSkips failed endpoints in a row look like an outage: halt.
func (r *runner) recentOutcome(failed bool) bool {
	if !failed {
		r.skips = 0
		return true
	}
	r.skips++
	if r.skips >= maxConsecutiveSkips {
		r.res.Err = fmt.Errorf("%w: %d endpoints in a row failed with HTTP 5xx", garmin.ErrUpstream, r.skips)
		r.halt = true
		return false
	}
	return true
}

// soft runs fn with HTTP 5xx errors logged instead of halting the run and
// reports whether one happened.
func (r *runner) soft(fn func() bool) (ok, failed bool) {
	r.soft5xx, r.got5xx = true, false
	ok = fn()
	failed = r.got5xx
	r.soft5xx, r.got5xx = false, false
	return ok, failed
}

func days(c [2]catalog.Date) int {
	n := 1
	for d := c[0]; d.Before(c[1]); d = d.AddDays(1) {
		n++
	}
	return n
}

func (r *runner) queueRetry(endpoint string, c [2]catalog.Date, add int) error {
	_, err := r.db.Exec(`INSERT INTO backfill_retry(endpoint, from_date, to_date, attempts, last_error, last_at)
		VALUES(?, ?, ?, ?, 'HTTP 5xx', ?)
		ON CONFLICT(endpoint, from_date, to_date) DO UPDATE SET attempts = attempts + excluded.attempts, last_at = excluded.last_at`,
		endpoint, c[0].String(), c[1].String(), add, r.o.Now().UTC().Format(time.RFC3339))
	return err
}

// retryQueued retries the queued chunks of one endpoint that have not used up
// their attempts. A success removes the row; a 5xx counts an attempt.
func (r *runner) retryQueued(ctx context.Context, e catalog.Endpoint) bool {
	rows, err := r.db.QueryContext(ctx, `SELECT from_date, to_date FROM backfill_retry
		WHERE endpoint = ? AND attempts < ? ORDER BY from_date DESC`, e.Name, maxChunkAttempts)
	if err != nil {
		r.res.Err, r.halt = err, true
		return false
	}
	var chunks [][2]catalog.Date
	for rows.Next() {
		var f, t string
		if err := rows.Scan(&f, &t); err != nil {
			rows.Close()
			r.res.Err, r.halt = err, true
			return false
		}
		fd, err1 := catalog.ParseDate(f)
		td, err2 := catalog.ParseDate(t)
		if err1 == nil && err2 == nil {
			chunks = append(chunks, [2]catalog.Date{fd, td})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		r.res.Err, r.halt = err, true
		return false
	}
	for _, c := range chunks {
		ok, failed := r.soft(func() bool { return r.fetchChunk(ctx, e, c) })
		if !ok {
			return false
		}
		if failed {
			err = r.queueRetry(e.Name, c, 1)
		} else {
			_, err = r.db.Exec(`DELETE FROM backfill_retry WHERE endpoint = ? AND from_date = ? AND to_date = ?`,
				e.Name, c[0].String(), c[1].String())
		}
		if err != nil {
			r.res.Err, r.halt = err, true
			return false
		}
	}
	return true
}
