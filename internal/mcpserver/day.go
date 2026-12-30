package mcpserver

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	todayDesc = "Today's snapshot in the profile's time zone: same as day for today's date (daily totals, last night's sleep, HRV, today's activities, " +
		"baseline and delta), plus data_freshness and a warning if data is stale. If today's row is not synced yet, days is absent."
	dayDesc = "Everything about one calendar day. Input: date as YYYY-MM-DD (local date). Returns: days (steps, distance_m, resting_hr, stress, body battery, " +
		"intensity minutes, spo2 ...), sleep (the night that ended on this date; durations in seconds), hrv (ms), activities that started on this date, " +
		"data_freshness and warning. baseline = median of each numeric metric over the 30 days BEFORE the date (excluding it), per table, with window and n = days with data; " +
		"delta = day value minus that median (positive = above the personal norm). Metrics without data are omitted."
	baselineDays = 30
	maxSleepDays = 366
)

type dayInput struct {
	Date string `json:"date" jsonschema:"calendar date YYYY-MM-DD"`
}

func (t *tools) today(ctx context.Context, _ *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, obj, error) {
	date := t.now().In(t.profileLocation(ctx)).Format(dateLayout)
	res, err := t.dayData(ctx, date)
	return nil, res, err
}

func (t *tools) day(ctx context.Context, _ *mcp.CallToolRequest, in dayInput) (*mcp.CallToolResult, obj, error) {
	if _, err := parseDate("date", in.Date); err != nil {
		return nil, nil, err
	}
	res, err := t.dayData(ctx, in.Date)
	return nil, res, err
}

// profileLocation is the time zone from the archived profile, falling back to
// the machine's local zone.
func (t *tools) profileLocation(ctx context.Context) *time.Location {
	var tz sql.NullString
	err := t.db.QueryRowContext(ctx, `SELECT json_extract(body_json,'$.timeZone') FROM raw_latest_nonempty WHERE endpoint='profile' LIMIT 1`).Scan(&tz)
	if err == nil && tz.Valid {
		if loc, err := time.LoadLocation(tz.String); err == nil {
			return loc
		}
	}
	return time.Local
}

// baselineTables are the derived tables with one row per date whose numeric
// columns get a baseline.
var baselineTables = []string{"days", "sleep", "hrv"}

func (t *tools) dayData(ctx context.Context, date string) (obj, error) {
	res := obj{"date": date}
	current := map[string]obj{}
	var missing string
	for _, tbl := range baselineTables {
		rows, err := queryMaps(ctx, t.db, "SELECT * FROM "+tbl+" WHERE date=?", date)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			res[tbl] = rows[0]
			current[tbl] = rows[0]
		}
	}
	if _, ok := current["days"]; !ok {
		missing = fmt.Sprintf("No data for %s (not synced yet, or the date is outside the archive)", date)
	}
	acts, err := queryMaps(ctx, t.db, "SELECT "+activityListCols+` FROM activities WHERE substr(start_local,1,10)=? AND deleted_in_garmin_at IS NULL ORDER BY start_utc`, date)
	if err != nil {
		return nil, err
	}
	res["activities"] = acts

	d, _ := parseDate("date", date)
	from := d.AddDate(0, 0, -baselineDays).Format(dateLayout)
	to := d.AddDate(0, 0, -1).Format(dateLayout)
	baseline := obj{"window": obj{"from": from, "to": to}}
	delta := obj{}
	counts := obj{}
	for _, tbl := range baselineTables {
		rows, err := queryMaps(ctx, t.db, "SELECT * FROM "+tbl+" WHERE date BETWEEN ? AND ?", from, to)
		if err != nil {
			return nil, err
		}
		counts[tbl] = len(rows)
		med := medians(rows)
		baseline[tbl] = med
		dl := map[string]float64{}
		for col, m := range med {
			if v, ok := toFloat(current[tbl][col]); ok {
				dl[col] = round2(v - m)
			}
		}
		delta[tbl] = dl
	}
	baseline["n"] = counts
	res["baseline"] = baseline
	res["delta"] = delta
	if err := t.withFreshness(res, missing); err != nil {
		return nil, err
	}
	return res, nil
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// medians returns the median of every numeric column over rows, skipping
// columns that never have a value.
func medians(rows []obj) map[string]float64 {
	vals := map[string][]float64{}
	for _, r := range rows {
		for c, v := range r {
			if f, ok := toFloat(v); ok {
				vals[c] = append(vals[c], f)
			}
		}
	}
	out := map[string]float64{}
	for c, vs := range vals {
		sort.Float64s(vs)
		n := len(vs)
		m := vs[n/2]
		if n%2 == 0 {
			m = (vs[n/2-1] + vs[n/2]) / 2
		}
		out[c] = round2(m)
	}
	return out
}

const sleepDesc = "Sleep per night. Input: either date (YYYY-MM-DD, the date the sleep ended, i.e. the morning) or from+to (inclusive range). " +
	"Rows: total_s/deep_s/light_s/rem_s/awake_s in seconds, score 0-100, start/end in UTC and local, avg_hr, avg_respiration, avg_spo2, avg_stress. At most 366 nights."

type sleepInput struct {
	Date string `json:"date,omitempty" jsonschema:"single night, YYYY-MM-DD"`
	From string `json:"from,omitempty" jsonschema:"range start YYYY-MM-DD (inclusive)"`
	To   string `json:"to,omitempty" jsonschema:"range end YYYY-MM-DD (inclusive)"`
}

func (t *tools) sleep(ctx context.Context, _ *mcp.CallToolRequest, in sleepInput) (*mcp.CallToolResult, obj, error) {
	from, to := in.From, in.To
	switch {
	case in.Date != "":
		from, to = in.Date, in.Date
	case from == "" || to == "":
		return nil, nil, fmt.Errorf("provide either date or both from and to (YYYY-MM-DD)")
	}
	if err := dateRange(from, to); err != nil {
		return nil, nil, err
	}
	f, _ := parseDate("from", from)
	e, _ := parseDate("to", to)
	if e.Sub(f) >= maxSleepDays*24*time.Hour { // at most maxSleepDays nights
		return nil, nil, fmt.Errorf("range %s..%s is longer than %d days; split it or use trend", from, to, maxSleepDays)
	}
	rows, err := queryMaps(ctx, t.db, `SELECT * FROM sleep WHERE date BETWEEN ? AND ? ORDER BY date LIMIT 366`, from, to)
	if err != nil {
		return nil, nil, err
	}
	res := obj{"from": from, "to": to, "nights": rows}
	if err := t.withFreshness(res); err != nil {
		return nil, nil, err
	}
	return nil, res, nil
}
