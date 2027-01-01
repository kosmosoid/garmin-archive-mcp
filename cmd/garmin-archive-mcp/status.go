package main

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/freshness"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

// runStatus prints a human-readable archive status to stdout.
func runStatus(stdout, stderr io.Writer) int {
	paths, err := config.DefaultPaths()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	db, err := store.Open(paths.DB)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	defer db.Close()
	if err := writeStatus(stdout, db, paths, time.Now()); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func writeStatus(w io.Writer, db *store.DB, paths config.Paths, now time.Time) error {
	f, err := freshness.Compute(db.DB, now)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "Data freshness")
	if f.LastSuccessUTC != nil {
		fmt.Fprintf(w, "  last successful sync: %s\n", f.LastSuccessUTC.Format(time.RFC3339))
	} else {
		fmt.Fprintln(w, "  last successful sync: never")
	}
	latest := f.LatestDataDate
	if latest == "" {
		latest = "no data"
	}
	fmt.Fprintf(w, "  latest day with data: %s\n", latest)
	fmt.Fprintf(w, "  consecutive failed runs: %d\n", f.ConsecutiveFailures)
	if f.RunningSinceUTC != nil {
		fmt.Fprintf(w, "  sync in progress: started %s ago\n", now.Sub(*f.RunningSinceUTC).Round(time.Second))
	}
	if f.Warning != "" {
		fmt.Fprintf(w, "  warning: %s\n", f.Warning)
	}

	fmt.Fprintln(w, "\nBackfill by endpoint")
	rows, err := db.Query(`SELECT endpoint, backfill_cursor, oldest_date, done FROM sync_state ORDER BY endpoint`)
	if err != nil {
		return err
	}
	n := 0
	for rows.Next() {
		var ep string
		var cursor, oldest *string
		var done int
		if err := rows.Scan(&ep, &cursor, &oldest, &done); err != nil {
			rows.Close()
			return err
		}
		n++
		status := "in progress"
		if done == 1 {
			status = "done"
		}
		fmt.Fprintf(w, "  %s: cursor=%s, oldest date=%s, %s\n", ep, orDash(cursor), orDash(oldest), status)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if n == 0 {
		fmt.Fprintln(w, "  none yet")
	}

	var acts int
	if err := db.QueryRow(`SELECT COUNT(*) FROM activities WHERE deleted_in_garmin_at IS NULL`).Scan(&acts); err != nil {
		return err
	}
	fits := 0
	if entries, err := os.ReadDir(paths.FITDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				fits++
			}
		}
	}
	fmt.Fprintf(w, "\nActivities: %d, FIT files: %d\n", acts, fits)

	fmt.Fprintln(w, "\nRecent errors")
	erows, err := db.Query(`SELECT at, COALESCE(endpoint,''), COALESCE(key,''), message FROM sync_errors ORDER BY at DESC LIMIT 5`)
	if err != nil {
		return err
	}
	defer erows.Close()
	n = 0
	for erows.Next() {
		var at, ep, key, msg string
		if err := erows.Scan(&at, &ep, &key, &msg); err != nil {
			return err
		}
		n++
		fmt.Fprintf(w, "  %s %s %s: %s\n", at, ep, key, msg)
	}
	if err := erows.Err(); err != nil {
		return err
	}
	if n == 0 {
		fmt.Fprintln(w, "  none")
	}
	return nil
}

func orDash(s *string) string {
	if s == nil || *s == "" {
		return "-"
	}
	return *s
}
