// Package mcpserver exposes the derived Garmin archive to MCP clients over stdio.
package mcpserver

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kosmosoid/garmin-archive-mcp/internal/freshness"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

// Version is reported to MCP clients and by the version command. Release tags
// must match it.
const Version = "0.2.1"

const dateLayout = "2006-01-02"

// obj is the loosely typed JSON object returned by most tools.
type obj = map[string]any

type emptyInput struct{}

// Serve opens the database read-only and serves MCP over stdin/stdout until
// ctx is cancelled or the client disconnects. Logs go to stderr only, stdout
// belongs to the protocol.
func Serve(ctx context.Context, dbPath string) error {
	db, err := store.OpenReadOnly(dbPath)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer db.Close()
	log.SetOutput(os.Stderr)
	return newServer(db, time.Now).Run(ctx, &mcp.StdioTransport{})
}

// newServer registers all tools on a server backed by db. now is injectable
// for tests.
func newServer(db *sql.DB, now func() time.Time) *mcp.Server {
	s, _ := newServerTools(db, now)
	return s
}

// newServerTools is newServer that also returns the tools, so tests can tune
// them before connecting.
func newServerTools(db *sql.DB, now func() time.Time) (*mcp.Server, *tools) {
	s := mcp.NewServer(&mcp.Implementation{Name: "garmin-archive-mcp", Version: Version}, nil)
	t := &tools{db: db, now: now, sqlTimeout: defaultSQLTimeout}
	t.register(s)
	return s, t
}

type tools struct {
	db  *sql.DB
	now func() time.Time
	// sqlTimeout bounds one sql tool query; injectable for tests.
	sqlTimeout time.Duration
}

func (t *tools) register(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "today", Description: todayDesc}, t.today)
	mcp.AddTool(s, &mcp.Tool{Name: "day", Description: dayDesc}, t.day)
	mcp.AddTool(s, &mcp.Tool{Name: "sleep", Description: sleepDesc}, t.sleep)
	mcp.AddTool(s, &mcp.Tool{Name: "trend", Description: trendDesc()}, t.trend)
	mcp.AddTool(s, &mcp.Tool{Name: "activities", Description: activitiesDesc}, t.activities)
	mcp.AddTool(s, &mcp.Tool{Name: "activity", Description: activityDesc}, t.activity)
	mcp.AddTool(s, &mcp.Tool{Name: "sql", Description: sqlDesc}, t.sql)
	mcp.AddTool(s, &mcp.Tool{Name: "schema", Description: schemaDesc}, t.schema)
	mcp.AddTool(s, &mcp.Tool{Name: "sync_status", Description: syncStatusDesc}, t.syncStatus)
}

// queryMaps runs q and returns each row as a map; NULL columns are omitted to
// keep the JSON compact.
func queryMaps(ctx context.Context, db *sql.DB, q string, args ...any) ([]obj, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []obj{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := obj{}
		for i, c := range cols {
			switch v := vals[i].(type) {
			case nil:
			case []byte:
				m[c] = string(v)
			default:
				m[c] = v
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// parseDate validates a YYYY-MM-DD argument.
func parseDate(name, s string) (time.Time, error) {
	d, err := time.Parse(dateLayout, s)
	if err != nil {
		return d, fmt.Errorf("%s must be a date in YYYY-MM-DD format, got %q", name, s)
	}
	return d, nil
}

// dateRange validates from/to (inclusive) and their order.
func dateRange(from, to string) error {
	f, err := parseDate("from", from)
	if err != nil {
		return err
	}
	e, err := parseDate("to", to)
	if err != nil {
		return err
	}
	if e.Before(f) {
		return fmt.Errorf("to (%s) is before from (%s)", to, from)
	}
	return nil
}

func round2(v float64) float64 {
	return float64(int64(v*100+sign(v)*0.5)) / 100
}

func sign(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}

// freshnessOut is the data_freshness block of tool results.
type freshnessOut struct {
	LastSuccessUTC      *string  `json:"last_success_utc"`
	AgeHours            *float64 `json:"age_hours,omitempty"`
	LatestDataDate      string   `json:"latest_data_date"`
	AuthFailed          bool     `json:"auth_failed"`
	ConsecutiveFailures int      `json:"consecutive_failures"`
	SyncInProgress      bool     `json:"sync_in_progress"`
}

// freshness computes the data_freshness block and the warning text
// (empty when everything is fine).
func (t *tools) freshness() (freshnessOut, string, error) {
	now := t.now()
	f, err := freshness.Compute(t.db, now)
	if err != nil {
		return freshnessOut{}, "", err
	}
	out := freshnessOut{LatestDataDate: f.LatestDataDate, AuthFailed: f.AuthFailed, ConsecutiveFailures: f.ConsecutiveFailures, SyncInProgress: f.RunningSinceUTC != nil}
	if f.LastSuccessUTC != nil {
		s := f.LastSuccessUTC.Format(time.RFC3339)
		out.LastSuccessUTC = &s
		h := round2(now.Sub(*f.LastSuccessUTC).Hours())
		out.AgeHours = &h
	}
	return out, f.Warning, nil
}

// withFreshness adds data_freshness and (when non-empty) warning to res.
func (t *tools) withFreshness(res obj, extraWarnings ...string) error {
	fr, w, err := t.freshness()
	if err != nil {
		return err
	}
	res["data_freshness"] = fr
	for _, e := range extraWarnings {
		if e == "" {
			continue
		}
		if w != "" {
			w += ". "
		}
		w += e
	}
	if w != "" {
		res["warning"] = w
	}
	return nil
}

const syncStatusDesc = "Archive health: data_freshness (last successful sync, age in hours, latest date present in the days table, auth_failed, consecutive failed runs, sync_in_progress), " +
	"warning if data is stale, the first download is not finished or the Garmin key expired, the last sync run, and backfill progress per endpoint " +
	"(backfill_cursor = date up to which history has been downloaded going backwards, oldest_date = earliest date fetched, done = 1 when the whole history is archived)."

func (t *tools) syncStatus(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, obj, error) {
	res := obj{}
	if err := t.withFreshness(res); err != nil {
		return nil, nil, err
	}
	backfill, err := queryMaps(ctx, t.db, `SELECT endpoint, backfill_cursor, oldest_date, done, updated_at FROM sync_state ORDER BY endpoint`)
	if err != nil {
		return nil, nil, err
	}
	res["backfill"] = backfill
	runs, err := queryMaps(ctx, t.db, `SELECT started_at, finished_at, ok, requests, error, auth_failed FROM sync_runs ORDER BY started_at DESC LIMIT 1`)
	if err != nil {
		return nil, nil, err
	}
	if len(runs) > 0 {
		res["last_run"] = runs[0]
	}
	return nil, res, nil
}
