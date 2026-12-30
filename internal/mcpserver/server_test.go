package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/derive"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

const sampleID = "1000000001"

var (
	fixtureAt = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	// testNow is 18:00 in the fixture profile zone (Asia/Dhaka, UTC+6) on 2026-12-08.
	testNow = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
)

var fixtureKeys = map[string]string{
	"daily_summaries_v2": "2026-12-02..2026-12-08",
	"user_summary":       "2026-12-08",
	"sleep":              "2026-12-08",
	"hrv":                "2026-12-08",
	"hrv_range":          "2026-12-02..2026-12-08",
	"heart_rate":         "2026-12-08",
	"body_battery":       "2026-12-02..2026-12-08",
	"spo2":               "2026-12-08",
	"vo2max":             "2026-11-08..2026-12-08",
	"weight":             "2026-09-09..2026-12-08",
	"fitness_age":        "2026-12-08",
	"profile":            "me",
	"activity":           sampleID,
	"nutrition":          "2026-12-08",
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "api", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// newClient builds a derived database from the API fixtures and returns an
// MCP client session connected in-memory to a server over it.
func newClient(t *testing.T) *mcp.ClientSession {
	t.Helper()
	return newClientTimeout(t, 0)
}

// newClientTimeout is newClient with the sql tool timeout overridden (0 keeps the default).
func newClientTimeout(t *testing.T, sqlTimeout time.Duration) *mcp.ClientSession {
	t.Helper()
	path := filepath.Join(t.TempDir(), "garmin.db")
	w, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for ep, key := range fixtureKeys {
		if _, err := w.PutRaw(ep, key, 200, fixture(t, ep), fixtureAt); err != nil {
			t.Fatal(err)
		}
	}
	zip, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fit", "sample.zip"))
	if err != nil {
		t.Fatal(err)
	}
	fitDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(fitDir, sampleID+".zip"), zip, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := derive.Rebuild(context.Background(), w, config.Paths{FITDir: fitDir}); err != nil {
		t.Fatal(err)
	}
	started := testNow.Add(-time.Hour)
	if err := w.StartRun(started); err != nil {
		t.Fatal(err)
	}
	if err := w.FinishRun(started, testNow.Add(-30*time.Minute), true, 10, "", false); err != nil {
		t.Fatal(err)
	}
	w.Close()

	db, err := store.OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	srv, tl := newServerTools(db, func() time.Time { return testNow })
	if sqlTimeout > 0 {
		tl.sqlTimeout = sqlTimeout
	}
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// call invokes a tool and returns the decoded JSON object plus the error text
// when the tool reported an error.
func call(t *testing.T, cs *mcp.ClientSession, name string, args any) (obj, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		var sb strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				sb.WriteString(tc.Text)
			}
		}
		return nil, sb.String()
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out obj
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out, ""
}

func TestToday_IncludesBaselineAndFreshness(t *testing.T) {
	cs := newClient(t)
	out, errText := call(t, cs, "today", obj{})
	if errText != "" {
		t.Fatal(errText)
	}
	if out["date"] != "2026-12-08" {
		t.Fatalf("date = %v", out["date"])
	}
	if _, ok := out["days"].(obj); !ok {
		t.Fatalf("days missing: %v", out)
	}
	fr, ok := out["data_freshness"].(obj)
	if !ok || fr["latest_data_date"] != "2026-12-08" || fr["last_success_utc"] == nil {
		t.Fatalf("data_freshness = %v", out["data_freshness"])
	}
	base := out["baseline"].(obj)
	if base["window"].(obj)["from"] != "2026-11-08" || base["window"].(obj)["to"] != "2026-12-07" {
		t.Fatalf("window = %v", base["window"])
	}
	bd := base["days"].(obj)
	if _, ok := bd["steps"]; !ok {
		t.Fatalf("baseline has no steps: %v", bd)
	}
	days := out["days"].(obj)
	delta := out["delta"].(obj)["days"].(obj)
	steps, med, d := days["steps"].(float64), bd["steps"].(float64), delta["steps"].(float64)
	if diff := steps - med - d; diff > 0.011 || diff < -0.011 {
		t.Fatalf("delta %v != %v - %v", d, steps, med)
	}
}

func TestDay_InvalidDateAndMissingDay(t *testing.T) {
	cs := newClient(t)
	if _, e := call(t, cs, "day", obj{"date": "08.12.2026"}); !strings.Contains(e, "YYYY-MM-DD") {
		t.Fatalf("error = %q", e)
	}
	out, e := call(t, cs, "day", obj{"date": "2020-01-01"})
	if e != "" {
		t.Fatal(e)
	}
	if _, has := out["days"]; has || !strings.Contains(out["warning"].(string), "No data") {
		t.Fatalf("out = %v", out)
	}
}

func TestSleep_DateOrRange(t *testing.T) {
	cs := newClient(t)
	out, e := call(t, cs, "sleep", obj{"from": "2026-12-01", "to": "2026-12-09"})
	if e != "" {
		t.Fatal(e)
	}
	if n := len(out["nights"].([]any)); n == 0 {
		t.Fatal("no nights")
	}
	if _, e := call(t, cs, "sleep", obj{"from": "2020-01-01", "to": "2026-12-09"}); !strings.Contains(e, "longer than") {
		t.Fatalf("long range error = %q", e)
	}
	if _, e := call(t, cs, "sleep", obj{}); e == "" {
		t.Fatal("expected error without date")
	}
	// 366 nights are allowed; 367 (a 366-day difference) would be cut by LIMIT 366.
	if _, e := call(t, cs, "sleep", obj{"from": "2025-12-09", "to": "2026-12-09"}); e != "" {
		t.Errorf("366 nights rejected: %s", e)
	}
	if _, e := call(t, cs, "sleep", obj{"from": "2024-12-08", "to": "2025-12-09"}); !strings.Contains(e, "longer than") {
		t.Errorf("367 nights accepted: %q", e)
	}
}

func TestTrend_WeeklyBuckets(t *testing.T) {
	cs := newClient(t)
	out, e := call(t, cs, "trend", obj{"metric": "steps", "from": "2026-12-01", "to": "2026-12-08", "bucket": "week"})
	if e != "" {
		t.Fatal(e)
	}
	pts := out["points"].([]any)
	if len(pts) == 0 {
		t.Fatal("no points")
	}
	for _, p := range pts {
		per := p.(obj)["period"].(string)
		d, err := time.Parse(dateLayout, per)
		if err != nil || d.Weekday() != time.Monday {
			t.Fatalf("period %q is not a Monday", per)
		}
		if p.(obj)["n"].(float64) < 1 || p.(obj)["n"].(float64) > 7 {
			t.Fatalf("n = %v", p.(obj)["n"])
		}
	}
	// Daily buckets are one point per day with data.
	day, _ := call(t, cs, "trend", obj{"metric": "steps", "from": "2026-12-01", "to": "2026-12-08"})
	if len(day["points"].([]any)) < len(pts) {
		t.Fatalf("day points %d < week points %d", len(day["points"].([]any)), len(pts))
	}
}

func TestTrend_UnknownMetricError(t *testing.T) {
	cs := newClient(t)
	_, e := call(t, cs, "trend", obj{"metric": "blood_pressure", "from": "2026-12-01", "to": "2026-12-08"})
	if !strings.Contains(e, "unknown metric") {
		t.Fatalf("error = %q", e)
	}
	for _, m := range metricNames() {
		if !strings.Contains(e, m) {
			t.Fatalf("error does not list %q: %s", m, e)
		}
	}
}

func TestTrend_AllMetricsQueryable(t *testing.T) {
	cs := newClient(t)
	for _, m := range metricNames() {
		if _, e := call(t, cs, "trend", obj{"metric": m, "from": "2026-09-01", "to": "2026-12-08", "bucket": "month"}); e != "" {
			t.Errorf("%s: %s", m, e)
		}
	}
}

func TestActivities_ListAndFilter(t *testing.T) {
	cs := newClient(t)
	out, e := call(t, cs, "activities", obj{"from": "2026-12-09", "to": "2026-12-09"})
	if e != "" {
		t.Fatal(e)
	}
	if out["count"].(float64) != 1 {
		t.Fatalf("out = %v", out)
	}
	none, _ := call(t, cs, "activities", obj{"from": "2026-12-09", "to": "2026-12-09", "type": "running"})
	if none["count"].(float64) != 0 {
		t.Fatalf("type filter ignored: %v", none)
	}
	if out["limit_applied"] != float64(50) {
		t.Errorf("default limit_applied = %v", out["limit_applied"])
	}
	big, _ := call(t, cs, "activities", obj{"from": "2026-12-09", "to": "2026-12-09", "limit": 1000})
	if big["limit_applied"] != float64(200) {
		t.Errorf("clamped limit_applied = %v", big["limit_applied"])
	}
}

func TestActivity_RecordsDownsampledAndCapped(t *testing.T) {
	cs := newClient(t)
	full, e := call(t, cs, "activity", obj{"id": sampleID, "detail": "records", "every_s": 1})
	if e != "" {
		t.Fatal(e)
	}
	total := int(full["total_records"].(float64))
	if total == 0 {
		t.Fatal("no records")
	}
	ret := int(full["returned"].(float64))
	if ret > maxRecords || (total <= maxRecords && ret > total) {
		t.Fatalf("returned %d of %d", ret, total)
	}
	thin, _ := call(t, cs, "activity", obj{"id": sampleID, "detail": "records", "every_s": 60})
	if int(thin["returned"].(float64)) >= ret && ret > 2 {
		t.Fatalf("every_s=60 returned %v, every_s=1 returned %d", thin["returned"], ret)
	}
	recs := thin["records"].([]any)
	var prev time.Time
	for i, r := range recs {
		ts, _ := time.Parse(time.RFC3339, r.(obj)["ts_utc"].(string))
		if i > 0 && ts.Sub(prev) < 60*time.Second {
			t.Fatalf("records %d spaced %v", i, ts.Sub(prev))
		}
		prev = ts
	}
	laps, _ := call(t, cs, "activity", obj{"id": sampleID, "detail": "laps"})
	if len(laps["laps"].([]any)) == 0 {
		t.Fatal("no laps")
	}
	sum, _ := call(t, cs, "activity", obj{"id": sampleID})
	if sum["activity"].(obj)["id"] != sampleID {
		t.Fatalf("summary = %v", sum)
	}
	if _, e := call(t, cs, "activity", obj{"id": "nope"}); !strings.Contains(e, "not found") {
		t.Fatalf("error = %q", e)
	}
}

func TestSchema_TablesAndRawEndpoints(t *testing.T) {
	cs := newClient(t)
	out, e := call(t, cs, "schema", obj{})
	if e != "" {
		t.Fatal(e)
	}
	names := map[string]bool{}
	for _, tb := range out["tables"].([]any) {
		names[tb.(obj)["table"].(string)] = true
	}
	for _, n := range []string{"days", "sleep", "activities", "series"} {
		if !names[n] {
			t.Errorf("table %s missing", n)
		}
	}
	raw := out["raw_endpoints"].(obj)
	if !strings.Contains(raw["note"].(string), "raw_latest_nonempty") || len(raw["only_raw"].([]any)) != 7 {
		t.Fatalf("raw_endpoints = %v", raw)
	}
	present := raw["endpoints_present"].([]any)
	found := false
	for _, p := range present {
		found = found || p == "nutrition"
	}
	if !found {
		t.Fatalf("endpoints_present = %v", present)
	}
}

func TestSyncStatus(t *testing.T) {
	cs := newClient(t)
	out, e := call(t, cs, "sync_status", obj{})
	if e != "" {
		t.Fatal(e)
	}
	if out["data_freshness"].(obj)["age_hours"].(float64) != 0.5 {
		t.Fatalf("freshness = %v", out["data_freshness"])
	}
	if _, ok := out["warning"]; ok {
		t.Fatalf("unexpected warning %v", out["warning"])
	}
	if _, ok := out["backfill"].([]any); !ok {
		t.Fatalf("backfill = %v", out["backfill"])
	}
}

func TestTools_ListedWithDescriptions(t *testing.T) {
	cs := newClient(t)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"today": true, "day": true, "sleep": true, "trend": true, "activities": true, "activity": true, "schema": true, "sync_status": true, "sql": true}
	for _, tool := range res.Tools {
		if !want[tool.Name] {
			t.Errorf("unexpected tool %s", tool.Name)
		}
		delete(want, tool.Name)
		if len(tool.Description) < 40 {
			t.Errorf("tool %s has a short description: %q", tool.Name, tool.Description)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing tools: %v", want)
	}
}
