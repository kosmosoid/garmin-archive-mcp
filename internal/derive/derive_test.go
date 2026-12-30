package derive

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// fixtureKeys maps a fixture file to the raw archive key the syncer would use.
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
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "api", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "garmin.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func loadFixtures(t *testing.T, db *store.DB) {
	t.Helper()
	for ep, key := range fixtureKeys {
		if _, err := db.PutRaw(ep, key, 200, fixture(t, ep), t0); err != nil {
			t.Fatal(err)
		}
	}
}

func rebuild(t *testing.T, db *store.DB) {
	t.Helper()
	if err := Rebuild(context.Background(), db, config.Paths{}); err != nil {
		t.Fatal(err)
	}
}

// queryRow scans one row into dest.
func queryRow(t *testing.T, db *store.DB, q string, dest ...any) {
	t.Helper()
	if err := db.QueryRow(q).Scan(dest...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, db *store.DB, q string) (n int) {
	t.Helper()
	queryRow(t, db, q, &n)
	return n
}

func TestRebuild_DaysFromV2AndUserSummary(t *testing.T) {
	db := newDB(t)
	loadFixtures(t, db)
	// A user summary for a day v2 also covers, with different numbers: v2 must win.
	// A user summary for a day v2 does not cover: it fills that day.
	if _, err := db.PutRaw("user_summary", "2026-12-02", 200,
		[]byte(`{"calendarDate":"2026-12-02","totalSteps":1,"totalKilocalories":1,"activeKilocalories":1,"averageSpo2":1}`), t0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutRaw("user_summary", "2026-11-30", 200,
		[]byte(`{"calendarDate":"2026-11-30","totalSteps":1234,"restingHeartRate":50,"moderateIntensityMinutes":10,"vigorousIntensityMinutes":5}`), t0); err != nil {
		t.Fatal(err)
	}
	rebuild(t, db)

	if n := count(t, db, "SELECT COUNT(*) FROM days"); n != 8 {
		t.Fatalf("days rows = %d, want 7 from v2 + 1 user-summary-only", n)
	}
	var steps, kcal, active, rhr, minHR, maxHR, avgStress, maxStress, bbMin, bbMax, bbCh, bbDr, inten, spo2 float64
	queryRow(t, db, `SELECT steps, total_kcal, active_kcal, resting_hr, min_hr, max_hr, avg_stress, max_stress,
		bb_min, bb_max, bb_charged, bb_drained, intensity_min, avg_spo2 FROM days WHERE date='2026-12-02'`,
		&steps, &kcal, &active, &rhr, &minHR, &maxHR, &avgStress, &maxStress, &bbMin, &bbMax, &bbCh, &bbDr, &inten, &spo2)
	got := []float64{steps, kcal, active, rhr, minHR, maxHR, avgStress, maxStress, bbMin, bbMax, bbCh, bbDr, inten, spo2}
	want := []float64{8000, 2100, 400, 55, 50, 140, 25, 80, 20, 90, 70, 65, 40, 96}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("2026-12-02 column %d = %v, want %v (all: %v)", i, got[i], want[i], got)
		}
	}
	var s2 int
	var rhr2, inten2 float64
	var floors sql.NullFloat64
	queryRow(t, db, "SELECT steps, resting_hr, intensity_min, floors FROM days WHERE date='2026-11-30'", &s2, &rhr2, &inten2, &floors)
	if s2 != 1234 || rhr2 != 50 || inten2 != 20 || floors.Valid {
		t.Errorf("user-summary-only day = %d %v %v floors=%v, want 1234 50 20 NULL", s2, rhr2, inten2, floors)
	}
}

func TestRebuild_SleepStages(t *testing.T) {
	db := newDB(t)
	loadFixtures(t, db)
	rebuild(t, db)
	var total, deep, light, rem, awake, score, need int
	var startUTC, endUTC, startLocal, feedback string
	queryRow(t, db, `SELECT total_s, deep_s, light_s, rem_s, awake_s, score, need_min, start_utc, end_utc, start_local, feedback
		FROM sleep WHERE date='2026-12-08'`, &total, &deep, &light, &rem, &awake, &score, &need, &startUTC, &endUTC, &startLocal, &feedback)
	stages := deep + light + rem
	if d := total - stages; d < -awake || d > awake {
		t.Errorf("stages %d vs total %d differ by more than awake %d", stages, total, awake)
	}
	if score != 85 || need != 470 || feedback != "POSITIVE_LONG_AND_RECOVERING" {
		t.Errorf("score=%d need=%d feedback=%q", score, need, feedback)
	}
	if startUTC != "2026-12-07T16:30:00Z" || endUTC != "2026-12-08T00:30:00Z" {
		t.Errorf("utc window %s .. %s", startUTC, endUTC)
	}
	if startLocal != "2026-12-07T22:30:00" {
		t.Errorf("start_local = %s", startLocal)
	}
}

func TestRebuild_HRVBaseline(t *testing.T) {
	db := newDB(t)
	loadFixtures(t, db)
	rebuild(t, db)
	var last, high5, weekly, lo, hi int
	var status string
	queryRow(t, db, "SELECT last_night_avg, last_night_5min_high, weekly_avg, baseline_low, baseline_high, status FROM hrv WHERE date='2026-12-08'",
		&last, &high5, &weekly, &lo, &hi, &status)
	if last != 66 || high5 != 91 || weekly != 60 || lo != 54 || hi != 70 || status != "BALANCED" {
		t.Errorf("hrv 12-08 = %d %d %d %d %d %s", last, high5, weekly, lo, hi, status)
	}
	// Earlier days come from the range endpoint.
	queryRow(t, db, "SELECT weekly_avg, baseline_low FROM hrv WHERE date='2026-12-02'", &weekly, &lo)
	if weekly != 60 || lo != 54 {
		t.Errorf("hrv 12-02 = %d %d", weekly, lo)
	}
}

func TestRebuild_SeriesHRFromDailyHeartRate(t *testing.T) {
	db := newDB(t)
	loadFixtures(t, db)
	rebuild(t, db)
	// The fixture holds 50 heart-rate samples starting at 2026-12-07T18:00:00Z.
	if n := count(t, db, "SELECT COUNT(*) FROM series WHERE metric='hr'"); n != 50 {
		t.Fatalf("hr samples = %d, want 50", n)
	}
	var ts string
	var v float64
	queryRow(t, db, "SELECT ts_utc, value FROM series WHERE metric='hr' ORDER BY ts_utc LIMIT 1", &ts, &v)
	if ts != "2026-12-07T18:00:00Z" || v != 58 {
		t.Errorf("first hr sample = %s %v", ts, v)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM series WHERE metric='body_battery'"); n == 0 {
		t.Error("no body_battery samples")
	}
	if n := count(t, db, "SELECT COUNT(*) FROM series WHERE metric='spo2'"); n == 0 {
		t.Error("no spo2 samples")
	}
}

func TestRebuild_SeriesNewestFetchWins(t *testing.T) {
	db := newDB(t)
	// Two overlapping body battery ranges carry the same sample; the range
	// fetched last wins even though its key sorts first.
	ts := float64(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC).UnixMilli())
	body := func(v int) []byte {
		return []byte(fmt.Sprintf(`[{"date":"2026-12-06","bodyBatteryValuesArray":[[%.0f,%d]]}]`, ts, v))
	}
	if _, err := db.PutRaw("body_battery", "2026-12-05..2026-12-08", 200, body(40), t0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutRaw("body_battery", "2026-12-01..2026-12-08", 200, body(50), t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	rebuild(t, db)
	var v float64
	queryRow(t, db, "SELECT value FROM series WHERE metric='body_battery'", &v)
	if v != 50 {
		t.Errorf("value = %v, want 50 (newest fetch)", v)
	}
	if n := count(t, db, "SELECT COUNT(*) FROM series"); n != 1 {
		t.Errorf("series rows = %d", n)
	}
}

func TestRebuild_MetricsTables(t *testing.T) {
	db := newDB(t)
	loadFixtures(t, db)
	rebuild(t, db)
	var v float64
	var src string
	queryRow(t, db, "SELECT value, source_sport FROM vo2max WHERE date='2026-12-06' AND sport='generic'", &v, &src)
	if v != 48.3 || src != "walking" {
		t.Errorf("vo2max = %v %s", v, src)
	}
	var kg float64
	var fat, muscle sql.NullFloat64
	queryRow(t, db, "SELECT kg, body_fat_pct, muscle_kg FROM weight WHERE date='2026-11-23'", &kg, &fat, &muscle)
	if kg < 70.19 || kg > 70.21 || fat.Valid || muscle.Valid {
		t.Errorf("weight 11-23 = %v fat=%v muscle=%v (0 means not measured -> NULL)", kg, fat, muscle)
	}
	var fa float64
	var chrono int
	queryRow(t, db, "SELECT fitness_age, chrono_age FROM fitness_age WHERE date='2026-12-08'", &fa, &chrono)
	if fa != 32.5 || chrono != 35 {
		t.Errorf("fitness_age = %v %d", fa, chrono)
	}
}

func TestRebuild_EmptyLatestUsesPreviousNonEmpty(t *testing.T) {
	db := newDB(t)
	if _, err := db.PutRaw("sleep", "2026-12-08", 200, fixture(t, "sleep"), t0); err != nil {
		t.Fatal(err)
	}
	// A later fetch of the same night came back empty (and one failed).
	if _, err := db.PutRaw("sleep", "2026-12-08", 200, []byte("{}"), t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutRaw("sleep", "2026-12-08", 500, nil, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rebuild(t, db)
	if n := count(t, db, "SELECT COUNT(*) FROM sleep WHERE date='2026-12-08' AND total_s=27000"); n != 1 {
		t.Fatalf("sleep row lost after empty refetch (n=%d)", n)
	}
}

func TestRebuild_NewerVersionWins(t *testing.T) {
	db := newDB(t)
	// Overlapping ranges: the later fetch of a day replaces the earlier one.
	old := `{"data":[{"calendarDate":"2026-12-02","movement":{"steps":{"value":100}}}]}`
	newer := `{"data":[{"calendarDate":"2026-12-02","movement":{"steps":{"value":200}}}]}`
	if _, err := db.PutRaw("daily_summaries_v2", "2026-12-02..2026-12-08", 200, []byte(newer), t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutRaw("daily_summaries_v2", "2026-11-01..2026-12-02", 200, []byte(old), t0); err != nil {
		t.Fatal(err)
	}
	rebuild(t, db)
	if n := count(t, db, "SELECT steps FROM days WHERE date='2026-12-02'"); n != 200 {
		t.Fatalf("steps = %d, want 200", n)
	}
}

// dump renders every derived table in primary-key order.
func dump(t *testing.T, db *store.DB) string {
	t.Helper()
	var sb strings.Builder
	for _, tb := range append(append([]table{}, tables...), table{name: "schema_docs"}) {
		rows, err := db.Query("SELECT * FROM " + tb.name + " ORDER BY 1, 2")
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		fmt.Fprintf(&sb, "# %s\n", tb.name)
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&sb, vals...)
		}
		rows.Close()
	}
	return sb.String()
}

func TestRebuild_Idempotent(t *testing.T) {
	db := newDB(t)
	loadFixtures(t, db)
	rebuild(t, db)
	first := dump(t, db)
	rebuild(t, db)
	if second := dump(t, db); second != first {
		t.Fatal("second rebuild changed the tables")
	}
	if len(first) < 1000 {
		t.Fatalf("dump suspiciously small: %d bytes", len(first))
	}
}

func TestRebuild_EmptyArchive(t *testing.T) {
	db := newDB(t)
	rebuild(t, db)
	if n := count(t, db, "SELECT COUNT(*) FROM days"); n != 0 {
		t.Fatalf("days = %d", n)
	}
}

func TestSchemaDocs_EveryColumnDocumented(t *testing.T) {
	db := newDB(t)
	rebuild(t, db) // docs are written even when there is no data
	names := []string{"schema_docs"}
	for _, tb := range tables {
		names = append(names, tb.name)
	}
	for _, name := range names {
		rows, err := db.Query("SELECT name FROM pragma_table_info(?)", name)
		if err != nil {
			t.Fatal(err)
		}
		var cols []string
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				t.Fatal(err)
			}
			cols = append(cols, c)
		}
		rows.Close()
		if len(cols) == 0 {
			t.Fatalf("table %s does not exist", name)
		}
		for _, c := range cols {
			var d string
			err := db.QueryRow("SELECT description FROM schema_docs WHERE table_name=? AND column_name=?", name, c).Scan(&d)
			if err != nil || strings.TrimSpace(d) == "" {
				t.Errorf("%s.%s has no description (%v)", name, c, err)
			}
		}
		var n int
		db.QueryRow("SELECT COUNT(*) FROM schema_docs WHERE table_name=?", name).Scan(&n)
		if n != len(cols) {
			t.Errorf("%s: %d docs for %d columns (stale doc entries)", name, n, len(cols))
		}
	}
}
