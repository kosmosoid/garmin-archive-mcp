package derive

import "github.com/kosmosoid/garmin-archive-mcp/internal/store"

var sleepCols = []string{"date", "start_utc", "end_utc", "start_local", "end_local", "total_s", "deep_s", "light_s",
	"rem_s", "awake_s", "nap_s", "score", "score_qualifier", "feedback", "avg_hr", "avg_respiration",
	"lowest_respiration", "highest_respiration", "avg_spo2", "lowest_spo2", "avg_stress", "awake_count", "need_min"}

var sleepTable = table{name: "sleep", cols: sleepCols, docs: sleepDocs, build: buildSleep}

var sleepDocs = map[string]string{
	"date":                "Calendar date of waking up, YYYY-MM-DD. Primary key.",
	"start_utc":           "Sleep start, RFC3339 UTC.",
	"end_utc":             "Sleep end, RFC3339 UTC.",
	"start_local":         "Sleep start, local wall clock time YYYY-MM-DDTHH:MM:SS (no zone).",
	"end_local":           "Sleep end, local wall clock time YYYY-MM-DDTHH:MM:SS (no zone).",
	"total_s":             "Total sleep time = deep + light + REM, awake time excluded (seconds).",
	"deep_s":              "Deep sleep (seconds).",
	"light_s":             "Light sleep (seconds).",
	"rem_s":               "REM sleep (seconds).",
	"awake_s":             "Time awake during the sleep window (seconds).",
	"nap_s":               "Daytime nap time (seconds).",
	"score":               "Overall sleep score, 0-100.",
	"score_qualifier":     "Garmin's rating of the score (EXCELLENT, GOOD, FAIR, POOR).",
	"feedback":            "Garmin's sleep feedback code.",
	"avg_hr":              "Average heart rate during sleep (beats per minute).",
	"avg_respiration":     "Average respiration during sleep (breaths per minute).",
	"lowest_respiration":  "Lowest respiration during sleep (breaths per minute).",
	"highest_respiration": "Highest respiration during sleep (breaths per minute).",
	"avg_spo2":            "Average blood oxygen saturation during sleep (percent).",
	"lowest_spo2":         "Lowest blood oxygen saturation during sleep (percent).",
	"avg_stress":          "Average stress level during sleep, 0-100.",
	"awake_count":         "Number of awakenings (count).",
	"need_min":            "Sleep need for that night as computed by Garmin (minutes).",
}

// buildSleep reads the sleep endpoint: one flat object per night, keyed by
// the wake-up calendar date. Nights without any sleep data are skipped.
func buildSleep(db *store.DB) (*rowset, error) {
	rs := newRowset()
	rows, err := load(db, "sleep")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		b := r.body
		if num(b, "sleepTimeSeconds") == nil && num(b, "sleepStartTimestampGMT") == nil {
			continue
		}
		d := dateOf(b, r.key, "calendarDate")
		set := func(col string, v any) { rs.set(d, col, v) }
		set("date", d)
		set("start_utc", msUTC(num(b, "sleepStartTimestampGMT")))
		set("end_utc", msUTC(num(b, "sleepEndTimestampGMT")))
		set("start_local", msLocal(num(b, "sleepStartTimestampLocal")))
		set("end_local", msLocal(num(b, "sleepEndTimestampLocal")))
		set("total_s", num(b, "sleepTimeSeconds"))
		set("deep_s", num(b, "deepSleepSeconds"))
		set("light_s", num(b, "lightSleepSeconds"))
		set("rem_s", num(b, "remSleepSeconds"))
		set("awake_s", num(b, "awakeSleepSeconds"))
		set("nap_s", num(b, "napTimeSeconds"))
		set("score", num(b, "sleepScores", "overall", "value"))
		set("score_qualifier", str(b, "sleepScores", "overall", "qualifierKey"))
		set("feedback", str(b, "sleepScoreFeedback"))
		set("avg_hr", num(b, "avgHeartRate"))
		set("avg_respiration", num(b, "averageRespirationValue"))
		set("lowest_respiration", num(b, "lowestRespirationValue"))
		set("highest_respiration", num(b, "highestRespirationValue"))
		set("avg_spo2", num(b, "averageSpO2Value"))
		set("lowest_spo2", num(b, "lowestSpO2Value"))
		set("avg_stress", num(b, "avgSleepStress"))
		set("awake_count", num(b, "awakeCount"))
		set("need_min", num(b, "sleepNeed", "actual"))
	}
	return rs, nil
}
