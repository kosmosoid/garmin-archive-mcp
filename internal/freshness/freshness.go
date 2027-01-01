// Package freshness reports how current the archive is.
package freshness

import (
	"database/sql"
	"strings"
	"time"
)

// StaleAfter is the age of the last successful run past which data is stale.
const StaleAfter = 6 * time.Hour

const authWarning = "The Garmin API key has expired or was revoked: create a new one at connect.garmin.com/app/settings/personalApiToken"

// maxRunAge is the age past which an unfinished run is taken for a crashed one.
const maxRunAge = 6 * time.Hour

// Freshness summarises sync health for MCP and notifications.
type Freshness struct {
	LastSuccessUTC      *time.Time
	LatestDataDate      string
	AuthFailed          bool
	ConsecutiveFailures int
	// RunningSinceUTC is the start of the sync in progress, nil if there is none.
	RunningSinceUTC *time.Time
	Warning         string
}

// Compute derives freshness from sync_runs and the days table.
func Compute(db *sql.DB, now time.Time) (Freshness, error) {
	var f Freshness

	var last sql.NullString
	if err := db.QueryRow(`SELECT MAX(finished_at) FROM sync_runs WHERE ok=1`).Scan(&last); err != nil {
		return f, err
	}
	if last.Valid {
		t, err := time.Parse(time.RFC3339Nano, last.String)
		if err != nil {
			return f, err
		}
		t = t.UTC()
		f.LastSuccessUTC = &t
	}

	var date sql.NullString
	if err := db.QueryRow(`SELECT MAX(date) FROM days`).Scan(&date); err != nil {
		return f, err
	}
	f.LatestDataDate = date.String

	// Finished runs, newest first; unfinished rows are still in progress.
	rows, err := db.Query(`SELECT ok, auth_failed FROM sync_runs WHERE finished_at IS NOT NULL ORDER BY finished_at DESC, started_at DESC`)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	first, counting := true, true
	for rows.Next() {
		var ok, af sql.NullInt64
		if err := rows.Scan(&ok, &af); err != nil {
			return f, err
		}
		if first {
			f.AuthFailed = af.Int64 == 1 && ok.Int64 != 1
			first = false
		}
		if counting {
			if ok.Int64 == 1 {
				counting = false
			} else {
				f.ConsecutiveFailures++
			}
		}
		if !counting {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return f, err
	}

	// The newest run is in progress if it has no end yet.
	var started string
	var finished sql.NullString
	err = db.QueryRow(`SELECT started_at, finished_at FROM sync_runs ORDER BY started_at DESC LIMIT 1`).Scan(&started, &finished)
	if err != nil && err != sql.ErrNoRows {
		return f, err
	}
	if err == nil && !finished.Valid {
		t, err := time.Parse(time.RFC3339Nano, started)
		if err != nil {
			return f, err
		}
		if now.Sub(t) < maxRunAge {
			t = t.UTC()
			f.RunningSinceUTC = &t
		}
	}

	var w []string
	switch {
	case f.LastSuccessUTC == nil && f.RunningSinceUTC != nil:
		w = append(w, "The first download is still running: recent days appear first, older history follows")
	case f.LastSuccessUTC == nil:
		w = append(w, "No sync has succeeded yet")
	case now.Sub(*f.LastSuccessUTC) > StaleAfter:
		w = append(w, "Data is stale: the last successful sync was more than 6 hours ago")
	}
	if f.AuthFailed {
		w = append(w, authWarning)
	}
	f.Warning = strings.Join(w, ". ")
	return f, nil
}
