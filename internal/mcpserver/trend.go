package mcpserver

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// metric maps a public metric name to a SQL expression over one derived table.
type metric struct {
	table string
	expr  string
	where string // extra filter, may be empty
	unit  string
}

// metrics is the whitelist of trend metrics; names never reach SQL directly.
var metrics = map[string]metric{
	"resting_hr":      {"days", "resting_hr", "", "bpm"},
	"steps":           {"days", "steps", "", "steps/day"},
	"avg_stress":      {"days", "avg_stress", "", "0-100"},
	"bb_max":          {"days", "bb_max", "", "0-100 body battery"},
	"bb_min":          {"days", "bb_min", "", "0-100 body battery"},
	"intensity_min":   {"days", "intensity_min", "", "minutes/day"},
	"avg_spo2":        {"days", "avg_spo2", "", "percent"},
	"avg_respiration": {"days", "avg_respiration", "", "breaths/min"},
	"sleep_total_h":   {"sleep", "total_s/3600.0", "", "hours"},
	"sleep_deep_h":    {"sleep", "deep_s/3600.0", "", "hours"},
	"sleep_score":     {"sleep", "score", "", "0-100"},
	"hrv_last_night":  {"hrv", "last_night_avg", "", "ms"},
	"hrv_weekly":      {"hrv", "weekly_avg", "", "ms"},
	"vo2max":          {"vo2max", "value", "sport='generic'", "ml/kg/min (generic = running/walking estimate)"},
	"weight_kg":       {"weight", "kg", "", "kg"},
}

func metricNames() []string {
	n := make([]string, 0, len(metrics))
	for k := range metrics {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

func trendDesc() string {
	return "Average of a daily metric per bucket over a date range, for spotting trends. Input: metric, from and to (YYYY-MM-DD, inclusive), bucket = day|week|month (default day). " +
		"Output points: period (day: the date; week: the Monday of the week; month: YYYY-MM), avg (arithmetic mean of the days that have a value, rounded to 2 decimals), n (number of days averaged). " +
		"Allowed metrics: " + strings.Join(metricNames(), ", ") + ". Units: resting_hr bpm; steps per day; avg_stress 0-100; bb_max/bb_min body battery 0-100; " +
		"intensity_min minutes per day; sleep_*_h hours; sleep_score and hrv in 0-100 / milliseconds; vo2max ml/kg/min; weight_kg kilograms; avg_spo2 percent; avg_respiration breaths/min."
}

type trendInput struct {
	Metric string `json:"metric" jsonschema:"one of the allowed metric names"`
	From   string `json:"from" jsonschema:"range start YYYY-MM-DD (inclusive)"`
	To     string `json:"to" jsonschema:"range end YYYY-MM-DD (inclusive)"`
	Bucket string `json:"bucket,omitempty" jsonschema:"day, week or month; default day"`
}

var bucketExpr = map[string]string{
	"day":   "date",
	"week":  "date(date,'weekday 0','-6 days')",
	"month": "substr(date,1,7)",
}

func (t *tools) trend(ctx context.Context, _ *mcp.CallToolRequest, in trendInput) (*mcp.CallToolResult, obj, error) {
	m, ok := metrics[in.Metric]
	if !ok {
		return nil, nil, fmt.Errorf("unknown metric %q; allowed: %s", in.Metric, strings.Join(metricNames(), ", "))
	}
	if in.Bucket == "" {
		in.Bucket = "day"
	}
	bexpr, ok := bucketExpr[in.Bucket]
	if !ok {
		return nil, nil, fmt.Errorf("unknown bucket %q; allowed: day, week, month", in.Bucket)
	}
	if err := dateRange(in.From, in.To); err != nil {
		return nil, nil, err
	}
	// m.table, m.expr, m.where and bexpr come from the constant maps above.
	q := "SELECT " + bexpr + " AS period, ROUND(AVG(" + m.expr + "), 2) AS avg, COUNT(" + m.expr + ") AS n FROM " + m.table +
		" WHERE date BETWEEN ? AND ? AND " + m.expr + " IS NOT NULL"
	if m.where != "" {
		q += " AND " + m.where
	}
	q += " GROUP BY period ORDER BY period"
	points, err := queryMaps(ctx, t.db, q, in.From, in.To)
	if err != nil {
		return nil, nil, err
	}
	return nil, obj{"metric": in.Metric, "unit": m.unit, "bucket": in.Bucket, "from": in.From, "to": in.To, "points": points}, nil
}
