// Package derive rebuilds the wellness tables (days, sleep, hrv, vo2max,
// weight, fitness_age, series) from the raw JSON archive.
package derive

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

// table is one derived table: its columns (in DDL order, primary key
// included) and the function that computes its rows from the raw archive.
type table struct {
	name  string
	cols  []string
	docs  map[string]string // column -> description, stored in schema_docs
	build func(db *store.DB) (*rowset, error)
	// fill, used instead of build, streams the rows straight into the
	// (already cleared) table inside the rebuild transaction.
	fill func(ctx context.Context, tx *sql.Tx) error
}

var tables = []table{daysTable, sleepTable, hrvTable, vo2maxTable, weightTable, fitnessAgeTable, seriesTable,
	activitiesTable, activityLapsTable, activityRecordsTable}

// schemaDocsDocs describes the schema_docs table itself.
var schemaDocsDocs = map[string]string{
	"table_name":  "Name of a derived table.",
	"column_name": "Column of that table.",
	"description": "Meaning and unit of the column.",
}

// writeDocs replaces the schema_docs rows with the column descriptions of
// every derived table, so SQL clients can learn the schema and units.
func writeDocs(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM schema_docs"); err != nil {
		return err
	}
	insert := func(table string, docs map[string]string) error {
		for col, desc := range docs {
			if _, err := tx.ExecContext(ctx, "INSERT INTO schema_docs(table_name, column_name, description) VALUES(?,?,?)", table, col, desc); err != nil {
				return err
			}
		}
		return nil
	}
	for _, t := range tables {
		if err := insert(t.name, t.docs); err != nil {
			return err
		}
	}
	return insert("schema_docs", schemaDocsDocs)
}

// Rebuild recomputes every derived table from the latest non-empty raw
// versions. Deleting and inserting happens in one transaction, so readers
// never see a half-built state; unknown JSON fields are ignored. Laps and
// records come from the newest FIT file of each activity under p.FITDir; a
// missing or corrupt file only leaves has_fit=0. A FIT file is parsed again
// only when its name, size or mtime (or the parser version) changed since the
// last rebuild; see RebuildFull.
func Rebuild(ctx context.Context, db *store.DB, p config.Paths) error {
	return rebuildTables(ctx, db, p, false)
}

// RebuildFull is Rebuild that also re-parses every FIT file.
func RebuildFull(ctx context.Context, db *store.DB, p config.Paths) error {
	return rebuildTables(ctx, db, p, true)
}

func rebuildTables(ctx context.Context, db *store.DB, p config.Paths, full bool) error {
	built := make([]*rowset, len(tables))
	for i, t := range tables {
		if t.build == nil { // streamed (fill) or filled from FIT files below
			continue
		}
		rs, err := t.build(db)
		if err != nil {
			return fmt.Errorf("derive %s: %w", t.name, err)
		}
		built[i] = rs
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, t := range tables {
		if t.build == nil && t.fill == nil {
			continue // activity_laps/records: maintained per activity by syncFIT
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+t.name); err != nil {
			return fmt.Errorf("derive %s: clear: %w", t.name, err)
		}
		var err error
		if t.fill != nil {
			err = t.fill(ctx, tx)
		} else {
			err = built[i].insert(ctx, tx, t)
		}
		if err != nil {
			return fmt.Errorf("derive %s: %w", t.name, err)
		}
	}
	if err := syncFIT(ctx, tx, p, built[tableIndex("activities")], full); err != nil {
		return fmt.Errorf("derive activity FIT data: %w", err)
	}
	if err := writeDocs(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func tableIndex(name string) int {
	for i, t := range tables {
		if t.name == name {
			return i
		}
	}
	panic("unknown table " + name)
}

// rowset collects the rows of one table. Rows are addressed by a key string
// that identifies the primary key; set never overrides a value with nil, so
// sources can be layered from lowest to highest priority.
type rowset struct {
	rows map[string]map[string]any
}

func newRowset() *rowset { return &rowset{rows: map[string]map[string]any{}} }

func (r *rowset) set(key, col string, v any) {
	if v == nil {
		return
	}
	row := r.rows[key]
	if row == nil {
		row = map[string]any{}
		r.rows[key] = row
	}
	row[col] = v
}

func (r *rowset) get(key, col string) any { return r.rows[key][col] }

func (r *rowset) insert(ctx context.Context, tx *sql.Tx, t table) error {
	stmt, err := tx.PrepareContext(ctx, fmt.Sprintf("INSERT INTO %s(%s) VALUES(%s)",
		t.name, strings.Join(t.cols, ","), strings.TrimSuffix(strings.Repeat("?,", len(t.cols)), ",")))
	if err != nil {
		return err
	}
	defer stmt.Close()
	keys := make([]string, 0, len(r.rows))
	for k := range r.rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	args := make([]any, len(t.cols))
	for _, k := range keys {
		for i, c := range t.cols {
			args[i] = r.rows[k][c]
		}
		if _, err := stmt.ExecContext(ctx, args...); err != nil {
			return fmt.Errorf("row %q: %w", k, err)
		}
	}
	return nil
}

// rawBody is one decoded raw version.
type rawBody struct {
	key  string
	body any
}

// load returns the decoded latest non-empty versions of endpoint, oldest
// fetch first, so that overlapping ranges are applied newest last. A body
// that is not valid JSON is skipped (the archive validates on write).
func load(db *store.DB, endpoint string) ([]rawBody, error) {
	var rows []store.RawRow
	for r, err := range db.LatestRaw(endpoint) {
		if err != nil {
			return nil, err
		}
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].FetchedAt.Before(rows[j].FetchedAt) })
	out := make([]rawBody, 0, len(rows))
	for _, r := range rows {
		var v any
		if json.Unmarshal(r.Body, &v) != nil {
			continue
		}
		out = append(out, rawBody{r.Key, v})
	}
	return out, nil
}

// at walks nested JSON objects; it returns nil when any step is missing.
func at(v any, path ...string) any {
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

// num returns the JSON number at path, or nil (SQL NULL).
func num(v any, path ...string) any {
	if f, ok := at(v, path...).(float64); ok {
		return f
	}
	return nil
}

// str returns the non-empty JSON string at path, or nil.
func str(v any, path ...string) any {
	if s, ok := at(v, path...).(string); ok && s != "" {
		return s
	}
	return nil
}

func list(v any, path ...string) []any {
	l, _ := at(v, path...).([]any)
	return l
}

// scale multiplies a number by k; nil stays nil.
func scale(v any, k float64) any {
	if f, ok := v.(float64); ok {
		return f * k
	}
	return nil
}

// nonZero maps 0 to nil: the API reports "not measured" body composition as 0.
func nonZero(v any) any {
	if f, ok := v.(float64); ok && f == 0 {
		return nil
	}
	return v
}

const (
	utcLayout   = time.RFC3339
	localLayout = "2006-01-02T15:04:05"
)

// msUTC formats epoch milliseconds as RFC3339 UTC.
func msUTC(v any) any {
	if f, ok := v.(float64); ok {
		return time.UnixMilli(int64(f)).UTC().Format(utcLayout)
	}
	return nil
}

// msLocal formats the "local" epoch milliseconds the API uses (UTC epoch
// shifted by the zone offset) as a local wall-clock time without zone.
func msLocal(v any) any {
	if f, ok := v.(float64); ok {
		return time.UnixMilli(int64(f)).UTC().Format(localLayout)
	}
	return nil
}

// dateOf returns the date string at path, falling back to fallback when it is absent.
func dateOf(v any, fallback string, path ...string) string {
	if s, ok := str(v, path...).(string); ok && len(s) >= 10 {
		return s[:10]
	}
	return fallback
}
