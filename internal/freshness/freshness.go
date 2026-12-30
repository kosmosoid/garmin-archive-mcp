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

// Freshness summarises sync health for MCP and notifications.
type Freshness struct {
	LastSuccessUTC      *time.Time
	LatestDataDate      string
	AuthFailed          bool
	ConsecutiveFailures int
	Warning             string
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

	var w []string
	switch {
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
