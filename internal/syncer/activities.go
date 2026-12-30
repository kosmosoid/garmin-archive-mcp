package syncer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/catalog"
	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/garmin"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

const (
	activityPageSize = 100
	reconcileEvery   = 7 * 24 * time.Hour

	epSearch   = "activity_search"
	epActivity = "activity"
	epWorkouts = "activity_workouts"

	stateActivities   = "activities"
	stateReconcile    = "reconcile"
	metaLastReconcile = "last_reconcile"
	metaReconcileSeen = "reconcile_seen"
)

// actView reads the fields of interest from both a search entry and an
// activity-service detail body, which name them differently.
type actView struct {
	ActivityID      int64    `json:"activityId"`
	ActivityName    string   `json:"activityName"`
	Description     string   `json:"description"`
	ActivityType    *typeKey `json:"activityType"`
	ActivityTypeDTO *typeKey `json:"activityTypeDTO"`
	Distance        *float64 `json:"distance"`
	Duration        *float64 `json:"duration"`
	StartTimeLocal  string   `json:"startTimeLocal"`
	SummaryDTO      *struct {
		Distance *float64 `json:"distance"`
		Duration *float64 `json:"duration"`
	} `json:"summaryDTO"`
}

// errFITCollision means a versioned FIT name is taken by different content.
var errFITCollision = errors.New("FIT version name already used with different content")

// searchResult is one parsed search page.
type searchResult struct {
	acts []actView
	end  bool
}

type typeKey struct {
	TypeKey string `json:"typeKey"`
}

// actFields are the user-editable or headline values compared by reconcile.
type actFields struct {
	name, typ, desc string
	dist, dur       float64
}

func (a actView) fields() actFields {
	f := actFields{name: a.ActivityName, desc: a.Description}
	for _, t := range []*typeKey{a.ActivityType, a.ActivityTypeDTO} {
		if t != nil && t.TypeKey != "" {
			f.typ = t.TypeKey
			break
		}
	}
	dist, dur := a.Distance, a.Duration
	if a.SummaryDTO != nil {
		if a.SummaryDTO.Distance != nil {
			dist = a.SummaryDTO.Distance
		}
		if a.SummaryDTO.Duration != nil {
			dur = a.SummaryDTO.Duration
		}
	}
	if dist != nil {
		f.dist = *dist
	}
	if dur != nil {
		f.dur = *dur
	}
	return f
}

func (a actFields) differs(b actFields) bool {
	return a.name != b.name || a.typ != b.typ || a.desc != b.desc ||
		math.Abs(a.dist-b.dist) >= 1 || math.Abs(a.dur-b.dur) >= 1
}

// syncActivities archives activities and their FIT files, then reconciles the
// list with Garmin when due. It is the standalone form of runner.activities;
// a halting condition is returned as an error (garmin.ErrBudget on budget
// exhaustion).
func syncActivities(ctx context.Context, f Fetcher, db *store.DB, p config.Paths, o Options) error {
	if o.Now == nil {
		o.Now = time.Now
	}
	r := &runner{f: f, db: db, o: o}
	r.activities(ctx, p)
	switch {
	case !r.halt:
		return nil
	case r.res.BudgetExhausted:
		return garmin.ErrBudget
	default:
		return r.res.Err
	}
}

// activities runs the new-activity pass, the activity backfill and, when due,
// the reconcile pass. It sets r.halt if the run must stop.
func (r *runner) activities(ctx context.Context, p config.Paths) {
	r.deepActivities(ctx, p, catalog.Date{})
}

// deepActivities pages through the activity history down to lower (no bound
// if zero), retries missing FIT files and reconciles when due.
func (r *runner) deepActivities(ctx context.Context, p config.Paths, lower catalog.Date) {
	if r.halt {
		return
	}
	if !r.newAndBackfill(ctx, p, true, lower) {
		return
	}
	if !r.fitCatchUp(ctx, p, 0) || r.searchFailed {
		return // a failed search page would make the reconcile see a partial list
	}
	r.reconcile(ctx, p)
}

func (r *runner) stop(err error) bool {
	r.res.Err, r.halt = err, true
	return false
}

// searchPage fetches and archives one search page. end is true if it was the
// last page. ok is false if the run halted or the page could not be used.
func (r *runner) searchPage(ctx context.Context, start int) (acts []actView, end, ok bool) {
	// A page fetched earlier in this run (new pass, backfill) is reused by reconcile.
	if pg, hit := r.pages[start]; hit {
		return pg.acts, pg.end, true
	}
	defer func() {
		if ok {
			if r.pages == nil {
				r.pages = map[int]searchResult{}
			}
			r.pages[start] = searchResult{acts, end}
		}
	}()
	key := "start=" + strconv.Itoa(start)
	status, body, cont := r.fetchBody(ctx, epSearch, key, activitySearch, url.Values{
		"start": {strconv.Itoa(start)}, "limit": {strconv.Itoa(activityPageSize)}, "sortOrder": {"desc"},
	})
	if !cont || status == 0 {
		return nil, false, false
	}
	switch status {
	case 204:
		return nil, true, true
	case 200:
	default:
		if status == 404 { // other statuses were logged by fetchBody
			r.logError(epSearch, key, "GET "+activitySearch+": HTTP 404")
		}
		return nil, false, false
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		r.logError(epSearch, key, "search page is not a JSON array")
		return nil, false, false
	}
	for _, m := range raw {
		var a actView
		if json.Unmarshal(m, &a) == nil && a.ActivityID != 0 {
			acts = append(acts, a)
		}
	}
	return acts, len(raw) < activityPageSize, !r.halt
}

// newAndBackfill downloads activities not yet archived: it pages newest first
// until a page holds nothing new, then (if deep) resumes the backfill from its
// cursor. Paging stops after a page that reaches back before lower (when set);
// such a stop does not mark the backfill done. It returns false if the run halted.
func (r *runner) newAndBackfill(ctx context.Context, p config.Paths, deep bool, lower catalog.Date) bool {
	reachesBound := func(acts []actView) bool {
		if lower.Y == 0 {
			return false
		}
		for _, a := range acts {
			if len(a.StartTimeLocal) >= 10 {
				if d, err := catalog.ParseDate(a.StartTimeLocal[:10]); err == nil && d.Before(lower) {
					return true
				}
			}
		}
		return false
	}
	st, ok, err := r.db.GetState(stateActivities)
	if err != nil {
		return r.stop(err)
	}
	cursor, done := 0, false
	if ok && !r.o.Full {
		cursor, _ = strconv.Atoi(st.BackfillCursor)
		done = st.Done
	} else {
		st = store.State{}
	}
	save := func() bool {
		st.BackfillCursor, st.Done, st.UpdatedAt = strconv.Itoa(cursor), done, r.o.Now()
		if err := r.db.SetState(stateActivities, st); err != nil {
			return r.stop(err)
		}
		return true
	}

	// process downloads the activities of a page that are unknown (all of them
	// with Full) and reports how many it handled.
	process := func(acts []actView) (n int, ok bool) {
		for _, a := range acts {
			id := strconv.FormatInt(a.ActivityID, 10)
			has, err := r.db.Has(epActivity, id)
			if err != nil {
				return n, r.stop(err)
			}
			if has && !r.o.Full {
				continue
			}
			n++
			if !r.fetchActivity(ctx, p, id, !has) {
				return n, false
			}
		}
		return n, true
	}

	reachedEnd := false
	for start := 0; ; start += activityPageSize {
		acts, end, ok := r.searchPage(ctx, start)
		if !ok {
			r.searchFailed = !r.halt
			return !r.halt
		}
		n, ok := process(acts)
		if !ok {
			return false
		}
		if start+activityPageSize > cursor {
			cursor = start + activityPageSize
		}
		if end {
			reachedEnd, done = true, true
		}
		if !save() {
			return false
		}
		if !end && reachesBound(acts) {
			return true
		}
		if end || (n == 0 && !r.o.Full) {
			break
		}
	}
	if reachedEnd || done || !deep {
		return true
	}
	for start := cursor; ; start += activityPageSize {
		acts, end, ok := r.searchPage(ctx, start)
		if !ok {
			r.searchFailed = !r.halt
			return !r.halt
		}
		if _, ok := process(acts); !ok {
			return false
		}
		cursor = start + activityPageSize
		done = end
		if !save() {
			return false
		}
		if end || reachesBound(acts) {
			return true
		}
	}
}

// fetchActivity archives workouts, the FIT file and the details of one
// activity. The details come last: their presence marks the activity as known,
// so an interrupted run redoes the rest. The FIT file is downloaded when
// fresh is set or no archive exists yet. It returns false if the run halted.
func (r *runner) fetchActivity(ctx context.Context, p config.Paths, id string, fresh bool) bool {
	if _, _, ok := r.fetchBody(ctx, epWorkouts, id, "/activity-service/activity/"+id+"/workouts", nil); !ok {
		return false
	}
	if fresh || !fileExists(filepath.Join(p.FITDir, id+".zip")) {
		if !r.downloadFIT(ctx, p, id) {
			return false
		}
	}
	_, _, ok := r.fetchBody(ctx, epActivity, id, "/activity-service/activity/"+id, nil)
	return ok
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// downloadFIT stores the FIT archive of an activity. A missing or empty
// download is logged and is not an error. It returns false if the run halted.
func (r *runner) downloadFIT(ctx context.Context, p config.Paths, id string) bool {
	if r.halt {
		return false
	}
	if r.fitTried == nil {
		r.fitTried = map[string]bool{}
	}
	r.fitTried[id] = true
	path := "/download-service/files/activity/" + id
	data, err := r.f.Download(ctx, path)
	if err != nil {
		r.fail("activity_fit", id, err)
		if !r.halt {
			return r.noteFITFailure(id, err.Error())
		}
		return false
	}
	if len(data) == 0 {
		r.logError("activity_fit", id, "GET "+path+": empty download")
		return r.noteFITFailure(id, "empty download")
	}
	if err := r.saveFIT(p, id, data); errors.Is(err, errFITCollision) {
		r.logError("activity_fit", id, "not saved: "+err.Error())
		return !r.halt
	} else if err != nil {
		return r.stop(fmt.Errorf("save FIT %s: %w", id, err))
	}
	if _, err := r.db.Exec(`DELETE FROM fit_download_attempts WHERE activity_id = ?`, id); err != nil {
		return r.stop(err)
	}
	return true
}

// maxFITAttempts bounds how often a missing FIT file is requested in total.
const maxFITAttempts = 3

// noteFITFailure counts a failed FIT download that did not halt the run.
func (r *runner) noteFITFailure(id, msg string) bool {
	_, err := r.db.Exec(`INSERT INTO fit_download_attempts(activity_id, attempts, last_error, last_at)
		VALUES(?, 1, ?, ?)
		ON CONFLICT(activity_id) DO UPDATE SET attempts = attempts + 1, last_error = excluded.last_error, last_at = excluded.last_at`,
		id, msg, r.o.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return r.stop(err)
	}
	return true
}

// fitCatchUp retries the FIT download for archived activities that still have
// no FIT file, newest first, skipping deleted activities, activities already
// tried in this run and those that failed maxFITAttempts times. It returns
// false if the run halted.
// fitCatchUp downloads missing FIT files, newest activities first. A limit
// above zero caps how many of the newest candidates are tried.
func (r *runner) fitCatchUp(ctx context.Context, p config.Paths, limit int) bool {
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT key FROM raw_versions
		WHERE endpoint = ? AND body_json IS NOT NULL
		  AND key NOT IN (SELECT id FROM activity_tombstones)
		  AND key NOT IN (SELECT activity_id FROM fit_download_attempts WHERE attempts >= ?)
		ORDER BY CAST(key AS INTEGER) DESC`, epActivity, maxFITAttempts)
	if err != nil {
		return r.stop(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return r.stop(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return r.stop(err)
	}
	rows.Close()
	if limit > 0 && len(ids) > limit {
		ids = ids[:limit]
	}
	for _, id := range ids {
		if r.fitTried[id] || fileExists(filepath.Join(p.FITDir, id+".zip")) {
			continue
		}
		if !r.downloadFIT(ctx, p, id) {
			return false
		}
	}
	return true
}

// saveFIT writes fit/<id>.zip. If that file exists with different content the
// data goes to fit/<id>.<UTC yyyymmddThhmmss>.zip instead; nothing is overwritten.
func (r *runner) saveFIT(p config.Paths, id string, data []byte) error {
	if err := os.MkdirAll(p.FITDir, 0o700); err != nil {
		return err
	}
	dst := filepath.Join(p.FITDir, id+".zip")
	if old, err := os.ReadFile(dst); err == nil {
		if sha256.Sum256(old) == sha256.Sum256(data) {
			return nil
		}
		dst = filepath.Join(p.FITDir, id+"."+r.o.Now().UTC().Format("20060102T150405")+".zip")
		if old, err := os.ReadFile(dst); err == nil {
			if bytes.Equal(old, data) {
				return nil
			}
			return fmt.Errorf("%w: %s", errFITCollision, filepath.Base(dst))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(p.FITDir, ".fit-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

// reconcileDue reports whether a reconcile pass should run now.
func (r *runner) reconcileDue(inProgress bool) (bool, error) {
	if r.o.Reconcile || inProgress {
		return true, nil
	}
	v, ok, err := r.db.Meta(metaLastReconcile)
	if err != nil || !ok {
		return true, err
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return true, nil
	}
	return r.o.Now().Sub(t) >= reconcileEvery, nil
}

// reconcile walks the whole Garmin activity list (resumable): activities
// missing from Garmin get a tombstone, edited ones are downloaded again.
func (r *runner) reconcile(ctx context.Context, p config.Paths) {
	st, ok, err := r.db.GetState(stateReconcile)
	if err != nil {
		r.stop(err)
		return
	}
	inProgress := ok && !st.Done && st.BackfillCursor != ""
	due, err := r.reconcileDue(inProgress)
	if err != nil {
		r.stop(err)
		return
	}
	if !due {
		return
	}

	start, seen := 0, map[string]bool{}
	if inProgress {
		start, _ = strconv.Atoi(st.BackfillCursor)
		if v, _, err := r.db.Meta(metaReconcileSeen); err == nil {
			for _, id := range strings.Fields(v) {
				seen[id] = true
			}
		}
	}
	known := map[string]actFields{}
	for row, err := range r.db.LatestRaw(epActivity) {
		if err != nil {
			r.stop(err)
			return
		}
		var a actView
		if json.Unmarshal(row.Body, &a) == nil {
			known[row.Key] = a.fields()
		}
	}

	for ; ; start += activityPageSize {
		acts, end, ok := r.searchPage(ctx, start)
		if !ok {
			return
		}
		for _, a := range acts {
			id := strconv.FormatInt(a.ActivityID, 10)
			seen[id] = true
			old, isKnown := known[id]
			if isKnown && !old.differs(a.fields()) {
				continue
			}
			has, err := r.db.Has(epActivity, id)
			if err != nil {
				r.stop(err)
				return
			}
			if !r.fetchActivity(ctx, p, id, !has) {
				return
			}
		}
		if end {
			break
		}
		ids := make([]string, 0, len(seen))
		for id := range seen {
			ids = append(ids, id)
		}
		if err := r.db.SetMeta(metaReconcileSeen, strings.Join(ids, " ")); err != nil {
			r.stop(err)
			return
		}
		st = store.State{BackfillCursor: strconv.Itoa(start + activityPageSize), UpdatedAt: r.o.Now()}
		if err := r.db.SetState(stateReconcile, st); err != nil {
			r.stop(err)
			return
		}
	}
	if !r.finishReconcile(ctx, known, seen) {
		return
	}
	st = store.State{BackfillCursor: "", Done: true, UpdatedAt: r.o.Now()}
	if err := r.db.SetState(stateReconcile, st); err != nil {
		r.stop(err)
		return
	}
	if err := r.db.SetMeta(metaReconcileSeen, ""); err != nil {
		r.stop(err)
		return
	}
	if err := r.db.SetMeta(metaLastReconcile, r.o.Now().UTC().Format(time.RFC3339)); err != nil {
		r.stop(err)
	}
}

// finishReconcile tombstones known activities that Garmin no longer lists and
// clears tombstones of ones that came back. Each candidate is confirmed with a
// detail request first, since a resumed pass can miss an item when the list
// shifts between runs. It returns false if the run halted.
func (r *runner) finishReconcile(ctx context.Context, known map[string]actFields, seen map[string]bool) bool {
	for id := range seen {
		res, err := r.db.Exec(`DELETE FROM activity_tombstones WHERE id=?`, id)
		if err != nil {
			return r.stop(err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			r.res.Changed++ // deleted_in_garmin_at must be cleared by the rebuild
		}
	}
	for id := range known {
		if seen[id] {
			continue
		}
		var one int
		err := r.db.QueryRow(`SELECT 1 FROM activity_tombstones WHERE id=?`, id).Scan(&one)
		if err == nil {
			continue
		}
		gone, ok := r.confirmGone(ctx, id)
		if !ok {
			return false
		}
		if !gone {
			continue
		}
		res, err := r.db.Exec(`INSERT OR IGNORE INTO activity_tombstones(id, deleted_in_garmin_at) VALUES(?,?)`,
			id, r.o.Now().UTC().Format(time.RFC3339))
		if err != nil {
			return r.stop(err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			r.res.Changed++ // deleted_in_garmin_at must reach the activities table
		}
	}
	return true
}

// confirmGone asks Garmin for the activity details to confirm a deletion. A
// 404/204 answer confirms it. Any other client error (403 included) only
// leaves the activity untombstoned and is logged, so it can never stall a
// run; budget, upstream, 401 and store errors halt it (ok is false).
func (r *runner) confirmGone(ctx context.Context, id string) (gone, ok bool) {
	if r.halt {
		return false, false
	}
	path := "/activity-service/activity/" + id
	status, body, err := r.f.Get(ctx, path, nil)
	var he *garmin.HTTPError
	if err != nil {
		switch {
		case errors.As(err, &he) && (he.Status == 404 || he.Status == 204):
			return true, true
		case errors.As(err, &he) && he.Status != 401 && !errors.Is(err, garmin.ErrUpstream):
			r.logError(epActivity, id, "confirm deletion: "+err.Error())
			return false, !r.halt
		}
		r.fail(epActivity, id, err)
		return false, !r.halt
	}
	switch status {
	case 200, 204, 404:
		changed, err := r.db.PutRaw(epActivity, id, status, body, r.o.Now())
		if errors.Is(err, store.ErrInvalidBody) {
			r.logError(epActivity, id, "confirm deletion: "+err.Error())
			return false, !r.halt
		}
		if err != nil {
			return false, r.stop(fmt.Errorf("archive %s/%s: %w", epActivity, id, err))
		}
		if changed {
			r.res.Changed++
		}
		return status != 200, !r.halt
	}
	r.logError(epActivity, id, fmt.Sprintf("confirm deletion: unexpected HTTP %d", status))
	return false, !r.halt
}
