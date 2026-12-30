package mcpserver

import (
	"context"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// activityListCols are the activity columns shown in lists and day summaries.
const activityListCols = "id, name, type, start_utc, start_local, distance_m, duration_s, avg_hr, max_hr, calories, aerobic_te, elev_gain_m, avg_speed_mps, has_fit"

const (
	defaultActivityLimit = 50
	maxActivityLimit     = 200
	defaultEveryS        = 10
	maxRecords           = 2000
)

const activitiesDesc = "List workouts that started in a date range (by local start date), newest first. Input: from, to (YYYY-MM-DD, inclusive), optional type " +
	"(Garmin activity type key, lowercase, e.g. running, walking, cycling, strength_training) and limit (default 50, max 200; limit_applied in the result shows the one used — count == limit_applied means there may be more). " +
	"Each item: id, name, type, start_utc/start_local, distance_m (metres), duration_s (seconds), avg_hr/max_hr (bpm), calories (kcal), aerobic_te (0-5), elev_gain_m, avg_speed_mps (m/s), has_fit (1 = laps/records available via the activity tool). " +
	"Activities deleted in Garmin are excluded."

type activitiesInput struct {
	From  string `json:"from" jsonschema:"range start YYYY-MM-DD (inclusive)"`
	To    string `json:"to" jsonschema:"range end YYYY-MM-DD (inclusive)"`
	Type  string `json:"type,omitempty" jsonschema:"activity type filter, e.g. running"`
	Limit int    `json:"limit,omitempty" jsonschema:"max rows, default 50, max 200"`
}

func (t *tools) activities(ctx context.Context, _ *mcp.CallToolRequest, in activitiesInput) (*mcp.CallToolResult, obj, error) {
	if err := dateRange(in.From, in.To); err != nil {
		return nil, nil, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = defaultActivityLimit
	}
	if limit > maxActivityLimit {
		limit = maxActivityLimit
	}
	q := "SELECT " + activityListCols + ` FROM activities WHERE substr(start_local,1,10) BETWEEN ? AND ? AND deleted_in_garmin_at IS NULL`
	args := []any{in.From, in.To}
	if in.Type != "" {
		q += " AND type=?"
		args = append(args, in.Type)
	}
	q += " ORDER BY start_utc DESC LIMIT ?"
	args = append(args, limit)
	rows, err := queryMaps(ctx, t.db, q, args...)
	if err != nil {
		return nil, nil, err
	}
	return nil, obj{"from": in.From, "to": in.To, "count": len(rows), "limit_applied": limit, "activities": rows}, nil
}

const activityDesc = "One workout in detail. Input: id (from the activities tool) and detail = summary (all activity columns, default), laps (per-lap rows) or " +
	"records (time series from the FIT file: hr bpm, speed_mps m/s, alt_m metres, cadence, power W, distance_m metres, lat/lon degrees, temp_c). " +
	"records are thinned to one point per every_s seconds (default 10) and capped at 2000 rows; truncated=true means the cap cut the end, raise every_s to cover the whole activity. " +
	"Laps and records exist only when has_fit = 1."

type activityInput struct {
	ID     string `json:"id" jsonschema:"activity id"`
	Detail string `json:"detail,omitempty" jsonschema:"summary, laps or records; default summary"`
	EveryS int    `json:"every_s,omitempty" jsonschema:"for records: keep one point per this many seconds, default 10"`
}

func (t *tools) activity(ctx context.Context, _ *mcp.CallToolRequest, in activityInput) (*mcp.CallToolResult, obj, error) {
	rows, err := queryMaps(ctx, t.db, "SELECT * FROM activities WHERE id=?", in.ID)
	if err != nil {
		return nil, nil, err
	}
	if len(rows) == 0 {
		return nil, nil, fmt.Errorf("activity %q not found", in.ID)
	}
	switch in.Detail {
	case "", "summary":
		return nil, obj{"id": in.ID, "detail": "summary", "activity": rows[0]}, nil
	case "laps":
		laps, err := queryMaps(ctx, t.db, "SELECT * FROM activity_laps WHERE activity_id=? ORDER BY idx", in.ID)
		if err != nil {
			return nil, nil, err
		}
		return nil, obj{"id": in.ID, "detail": "laps", "laps": laps}, nil
	case "records":
		return t.records(ctx, in)
	}
	return nil, nil, fmt.Errorf("unknown detail %q; allowed: summary, laps, records", in.Detail)
}

// records returns the activity's FIT records thinned to one point per every_s seconds.
func (t *tools) records(ctx context.Context, in activityInput) (*mcp.CallToolResult, obj, error) {
	every := in.EveryS
	if every <= 0 {
		every = defaultEveryS
	}
	all, err := queryMaps(ctx, t.db, "SELECT * FROM activity_records WHERE activity_id=? ORDER BY ts_utc", in.ID)
	if err != nil {
		return nil, nil, err
	}
	out, truncated, skipped := thinRecords(all, every, maxRecords)
	res := obj{"id": in.ID, "detail": "records", "every_s": every, "total_records": len(all),
		"returned": len(out), "truncated": truncated, "records": out}
	if skipped > 0 {
		res["skipped_invalid_timestamp"] = skipped
	}
	return nil, res, nil
}

// thinRecords keeps the first record and then each record at least everyS
// seconds after the previously kept one, in input (time) order. It stops at
// max rows and reports truncated if more would have been kept. Records without
// a parseable ts_utc are skipped and counted.
func thinRecords(recs []obj, everyS int, max int) (out []obj, truncated bool, skipped int) {
	every := time.Duration(everyS) * time.Second
	out = []obj{}
	var last time.Time
	for _, r := range recs {
		s, _ := r["ts_utc"].(string)
		ts, err := time.Parse(time.RFC3339, s)
		if err != nil {
			skipped++
			continue
		}
		if len(out) > 0 && ts.Sub(last) < every {
			continue
		}
		if len(out) >= max {
			truncated = true
			break
		}
		delete(r, "activity_id")
		out = append(out, r)
		last = ts
	}
	return out, truncated, skipped
}
