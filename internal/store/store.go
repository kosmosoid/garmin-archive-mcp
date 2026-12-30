// Package store owns the SQLite database: schema migrations, the append-only
// raw archive and sync bookkeeping.
package store

import (
	"database/sql"
	"embed"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver, registered as "sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// timeFormat is RFC3339Nano in UTC with a fixed number of fractional digits,
// so that stored strings sort lexicographically in chronological order
// (required by the MAX(fetched_at) views).
const timeFormat = "2006-01-02T15:04:05.000000000Z"

func fmtTime(t time.Time) string { return t.UTC().Format(timeFormat) }

func parseTime(s string) (time.Time, error) { return time.Parse(time.RFC3339Nano, s) }

// DB is the read-write database handle.
type DB struct {
	*sql.DB
}

// State is the per-endpoint backfill progress.
type State struct {
	BackfillCursor string
	OldestDate     string
	Done           bool
	UpdatedAt      time.Time
}

// Open opens (creating if needed) the database at path in WAL mode and applies
// pending migrations.
func Open(path string) (*DB, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	sdb, err := sql.Open("sqlite", "file:"+escapePath(path)+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db := &DB{sdb}
	if err := db.migrate(); err != nil {
		sdb.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return db, nil
}

// OpenReadOnly opens an existing database for reading only.
func OpenReadOnly(path string) (*sql.DB, error) {
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "query_only(1)")
	sdb, err := sql.Open("sqlite", "file:"+escapePath(path)+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	if err := sdb.Ping(); err != nil {
		sdb.Close()
		return nil, err
	}
	return sdb, nil
}

func escapePath(p string) string {
	return (&url.URL{Path: p}).EscapedPath()
}

func (d *DB) migrate() error {
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations(version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return err
	}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		version := strings.TrimSuffix(name, ".sql")
		var n int
		if err := d.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version=?`, version).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		tx, err := d.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(string(body)); err != nil {
			tx.Rollback()
			return fmt.Errorf("%s: %w", name, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES(?,?)`, version, fmtTime(time.Now())); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// GetState returns the backfill state for endpoint; ok is false if none is stored.
func (d *DB) GetState(endpoint string) (s State, ok bool, err error) {
	var cur, oldest, upd sql.NullString
	var done int
	err = d.QueryRow(`SELECT backfill_cursor, oldest_date, done, updated_at FROM sync_state WHERE endpoint=?`, endpoint).
		Scan(&cur, &oldest, &done, &upd)
	if err == sql.ErrNoRows {
		return State{}, false, nil
	}
	if err != nil {
		return State{}, false, err
	}
	s = State{BackfillCursor: cur.String, OldestDate: oldest.String, Done: done != 0}
	if upd.Valid && upd.String != "" {
		if s.UpdatedAt, err = parseTime(upd.String); err != nil {
			return State{}, false, err
		}
	}
	return s, true, nil
}

// SetState upserts the backfill state for endpoint.
func (d *DB) SetState(endpoint string, s State) error {
	done := 0
	if s.Done {
		done = 1
	}
	var upd any
	if !s.UpdatedAt.IsZero() {
		upd = fmtTime(s.UpdatedAt)
	}
	_, err := d.Exec(`INSERT INTO sync_state(endpoint, backfill_cursor, oldest_date, done, updated_at) VALUES(?,?,?,?,?)
		ON CONFLICT(endpoint) DO UPDATE SET backfill_cursor=excluded.backfill_cursor, oldest_date=excluded.oldest_date,
		done=excluded.done, updated_at=excluded.updated_at`,
		endpoint, s.BackfillCursor, s.OldestDate, done, upd)
	return err
}

// LogError records a non-fatal sync error.
func (d *DB) LogError(endpoint, key, msg string) error {
	_, err := d.Exec(`INSERT INTO sync_errors(at, endpoint, key, message) VALUES(?,?,?,?)`,
		fmtTime(time.Now()), endpoint, key, msg)
	return err
}

// StartRun records the beginning of a sync run.
func (d *DB) StartRun(at time.Time) error {
	_, err := d.Exec(`INSERT INTO sync_runs(started_at) VALUES(?)`, fmtTime(at))
	return err
}

// FinishRun completes the run identified by startedAt.
func (d *DB) FinishRun(startedAt, finishedAt time.Time, ok bool, requests int, errMsg string, authFailed bool) error {
	okI, afI := 0, 0
	if ok {
		okI = 1
	}
	if authFailed {
		afI = 1
	}
	var em any
	if errMsg != "" {
		em = errMsg
	}
	res, err := d.Exec(`UPDATE sync_runs SET finished_at=?, ok=?, requests=?, error=?, auth_failed=? WHERE started_at=?`,
		fmtTime(finishedAt), okI, requests, em, afI, fmtTime(startedAt))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("sync run %s not found", fmtTime(startedAt))
	}
	return nil
}

// Meta returns the value stored under k; ok is false if absent.
func (d *DB) Meta(k string) (v string, ok bool, err error) {
	err = d.QueryRow(`SELECT v FROM meta WHERE k=?`, k).Scan(&v)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return v, err == nil, err
}

// SetMeta upserts a meta value.
func (d *DB) SetMeta(k, v string) error {
	_, err := d.Exec(`INSERT INTO meta(k, v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
	return err
}
