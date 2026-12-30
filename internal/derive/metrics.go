package derive

import (
	"strings"

	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

var (
	hrvTable = table{name: "hrv", cols: []string{"date", "last_night_avg", "last_night_5min_high", "weekly_avg", "baseline_low", "baseline_high", "status"},
		docs: map[string]string{
			"date":                 "Calendar date of waking up, YYYY-MM-DD. Primary key.",
			"last_night_avg":       "Average overnight heart rate variability (milliseconds, RMSSD).",
			"last_night_5min_high": "Highest 5-minute HRV of the night (milliseconds).",
			"weekly_avg":           "7-day average of overnight HRV (milliseconds).",
			"baseline_low":         "Lower bound of the personal balanced HRV range (milliseconds).",
			"baseline_high":        "Upper bound of the personal balanced HRV range (milliseconds).",
			"status":               "Garmin HRV status (BALANCED, UNBALANCED, LOW, POOR).",
		}, build: buildHRV}
	vo2maxTable = table{name: "vo2max", cols: []string{"date", "sport", "value", "source_sport"},
		docs: map[string]string{
			"date":         "Date of the estimate, YYYY-MM-DD. Part of the primary key.",
			"sport":        "Estimate category: generic (running, walking, ...) or cycling. Part of the primary key.",
			"value":        "VO2 max (ml/kg/min), precise value when available.",
			"source_sport": "Activity sport the estimate came from, lowercase (e.g. walking); may be empty.",
		}, build: buildVO2Max}
	weightTable = table{name: "weight", cols: []string{"ts_utc", "date", "kg", "bmi", "body_fat_pct", "muscle_kg", "body_water_pct", "bone_kg"},
		docs: map[string]string{
			"ts_utc":         "Time of the weigh-in, RFC3339 UTC. Primary key.",
			"date":           "Local calendar date of the weigh-in, YYYY-MM-DD.",
			"kg":             "Body weight (kilograms; the API reports grams).",
			"bmi":            "Body mass index (kg/m2); empty when not reported.",
			"body_fat_pct":   "Body fat (percent); empty when the scale did not measure it.",
			"muscle_kg":      "Muscle mass (kilograms); empty when not measured.",
			"body_water_pct": "Body water (percent); empty when not measured.",
			"bone_kg":        "Bone mass (kilograms); empty when not measured.",
		}, build: buildWeight}
	fitnessAgeTable = table{name: "fitness_age", cols: []string{"date", "fitness_age", "chrono_age", "achievable_fitness_age"},
		docs: map[string]string{
			"date":                   "Date the value was requested for, YYYY-MM-DD. Primary key.",
			"fitness_age":            "Garmin fitness age (years).",
			"chrono_age":             "Chronological age (years).",
			"achievable_fitness_age": "Fitness age Garmin considers achievable (years).",
		}, build: buildFitnessAge}
)

// buildHRV reads the HRV summary of the nightly endpoint and of the range
// endpoint; both carry the same summary object, the nightly one wins.
func buildHRV(db *store.DB) (*rowset, error) {
	rs := newRowset()
	apply := func(s any) {
		d := dateOf(s, "", "calendarDate")
		if d == "" {
			return
		}
		rs.set(d, "date", d)
		rs.set(d, "last_night_avg", num(s, "lastNightAvg"))
		rs.set(d, "last_night_5min_high", num(s, "lastNight5MinHigh"))
		rs.set(d, "weekly_avg", num(s, "weeklyAvg"))
		rs.set(d, "baseline_low", num(s, "baseline", "balancedLow"))
		rs.set(d, "baseline_high", num(s, "baseline", "balancedUpper"))
		rs.set(d, "status", str(s, "status"))
	}
	ranged, err := load(db, "hrv_range")
	if err != nil {
		return nil, err
	}
	for _, r := range ranged {
		for _, s := range list(r.body, "hrvSummaries") {
			apply(s)
		}
	}
	nightly, err := load(db, "hrv")
	if err != nil {
		return nil, err
	}
	for _, r := range nightly {
		apply(at(r.body, "hrvSummary"))
	}
	return rs, nil
}

// buildVO2Max reads maxmet entries {generic, cycling}; sport is the category
// key and source_sport the activity sport that produced the value.
func buildVO2Max(db *store.DB) (*rowset, error) {
	rs := newRowset()
	rows, err := load(db, "vo2max")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		arr, _ := r.body.([]any)
		for _, e := range arr {
			for _, cat := range []string{"generic", "cycling"} {
				m := at(e, cat)
				d := dateOf(m, "", "calendarDate")
				v := num(m, "vo2MaxPreciseValue")
				if v == nil {
					v = num(m, "vo2MaxValue")
				}
				if d == "" || v == nil {
					continue
				}
				k := d + "|" + cat
				rs.set(k, "date", d)
				rs.set(k, "sport", cat)
				rs.set(k, "value", v)
				if s, ok := str(m, "sport").(string); ok {
					rs.set(k, "source_sport", strings.ToLower(s))
				}
			}
		}
	}
	return rs, nil
}

// buildWeight reads weight/all entries. The API reports grams and 0 for
// body-composition values the scale did not measure.
func buildWeight(db *store.DB) (*rowset, error) {
	rs := newRowset()
	rows, err := load(db, "weight")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		arr, _ := r.body.([]any)
		for _, e := range arr {
			ts, _ := msUTC(num(e, "timestampGMT")).(string)
			kg := scale(num(e, "weight"), 0.001)
			if ts == "" || kg == nil {
				continue
			}
			rs.set(ts, "ts_utc", ts)
			rs.set(ts, "date", str(e, "calendarDate"))
			rs.set(ts, "kg", kg)
			rs.set(ts, "bmi", nonZero(num(e, "bmi")))
			rs.set(ts, "body_fat_pct", nonZero(num(e, "bodyFat")))
			rs.set(ts, "muscle_kg", scale(nonZero(num(e, "muscleMass")), 0.001))
			rs.set(ts, "body_water_pct", nonZero(num(e, "bodyWater")))
			rs.set(ts, "bone_kg", scale(nonZero(num(e, "boneMass")), 0.001))
		}
	}
	return rs, nil
}

// buildFitnessAge reads the per-day fitness age; the response has no
// calendar date, so the raw key (the requested day) is the date.
func buildFitnessAge(db *store.DB) (*rowset, error) {
	rs := newRowset()
	rows, err := load(db, "fitness_age")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		fa := num(r.body, "fitnessAge")
		if fa == nil {
			continue
		}
		rs.set(r.key, "date", r.key)
		rs.set(r.key, "fitness_age", fa)
		rs.set(r.key, "chrono_age", num(r.body, "chronologicalAge"))
		rs.set(r.key, "achievable_fitness_age", num(r.body, "achievableFitnessAge"))
	}
	return rs, nil
}
