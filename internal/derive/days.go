package derive

import "github.com/kosmosoid/garmin-archive-mcp/internal/store"

var dayCols = []string{"date", "steps", "distance_m", "steps_goal", "floors", "total_kcal", "active_kcal", "bmr_kcal",
	"resting_hr", "min_hr", "max_hr", "avg_stress", "max_stress", "bb_min", "bb_max", "bb_charged", "bb_drained",
	"moderate_min", "vigorous_min", "intensity_min", "avg_respiration", "avg_spo2", "lowest_spo2"}

var daysTable = table{name: "days", cols: dayCols, docs: dayDocs, build: buildDays}

var dayDocs = map[string]string{
	"date":            "Local calendar date, YYYY-MM-DD. Primary key.",
	"steps":           "Total steps of the day (count).",
	"distance_m":      "Distance walked/run during the day (metres).",
	"steps_goal":      "Daily step goal (steps).",
	"floors":          "Floors climbed (count).",
	"total_kcal":      "Total energy burned, resting plus active (kcal).",
	"active_kcal":     "Active energy burned (kcal).",
	"bmr_kcal":        "Resting (basal) energy burned (kcal).",
	"resting_hr":      "Resting heart rate (beats per minute).",
	"min_hr":          "Lowest heart rate of the day (beats per minute).",
	"max_hr":          "Highest heart rate of the day (beats per minute).",
	"avg_stress":      "Average stress level, 0-100 (higher is more stressed).",
	"max_stress":      "Highest stress level of the day, 0-100.",
	"bb_min":          "Lowest Body Battery value of the day, 0-100.",
	"bb_max":          "Highest Body Battery value of the day, 0-100.",
	"bb_charged":      "Body Battery points gained during the day (points).",
	"bb_drained":      "Body Battery points lost during the day (points).",
	"moderate_min":    "Moderate intensity minutes (minutes).",
	"vigorous_min":    "Vigorous intensity minutes (minutes).",
	"intensity_min":   "Intensity minutes as Garmin counts them: moderate + 2 * vigorous (minutes).",
	"avg_respiration": "Average respiration rate over the day as reported by dailysummaries v2 (breaths per minute); empty when v2 has no data for the day.",
	"avg_spo2":        "Average blood oxygen saturation (percent).",
	"lowest_spo2":     "Lowest blood oxygen saturation of the day (percent).",
}

// dayFields maps a days column to its JSON path in one source.
type dayFields map[string][]string

// userSummaryFields: usersummary/daily (flat object).
var userSummaryFields = dayFields{
	"steps": {"totalSteps"}, "distance_m": {"totalDistanceMeters"}, "steps_goal": {"dailyStepGoal"},
	"floors": {"floorsAscended"}, "total_kcal": {"totalKilocalories"}, "active_kcal": {"activeKilocalories"},
	"bmr_kcal": {"bmrKilocalories"}, "resting_hr": {"restingHeartRate"}, "min_hr": {"minHeartRate"},
	"max_hr": {"maxHeartRate"}, "avg_stress": {"averageStressLevel"}, "max_stress": {"maxStressLevel"},
	"bb_min": {"bodyBatteryLowestValue"}, "bb_max": {"bodyBatteryHighestValue"},
	"bb_charged": {"bodyBatteryChargedValue"}, "bb_drained": {"bodyBatteryDrainedValue"},
	"moderate_min": {"moderateIntensityMinutes"}, "vigorous_min": {"vigorousIntensityMinutes"},
	"avg_spo2": {"averageSpo2"}, "lowest_spo2": {"lowestSpo2"},
}

// v2Fields: one element of dailysummaries v2 "data" (nested by topic).
var v2Fields = dayFields{
	"steps": {"movement", "steps", "value"}, "distance_m": {"movement", "steps", "distanceInMeters"},
	"steps_goal": {"movement", "steps", "goal"}, "floors": {"movement", "floorsAscended", "value"},
	"total_kcal": {"calories", "burnedTotal"}, "active_kcal": {"calories", "burnedActive"},
	"bmr_kcal": {"calories", "burnedResting"}, "resting_hr": {"heartRate", "restingValue"},
	"min_hr": {"heartRate", "minValue"}, "max_hr": {"heartRate", "maxValue"},
	"avg_stress": {"stress", "avgLevel"}, "max_stress": {"stress", "maxLevel"},
	"bb_min": {"bodyBattery", "minValue"}, "bb_max": {"bodyBattery", "maxValue"},
	"bb_charged": {"bodyBattery", "chargedValue"}, "bb_drained": {"bodyBattery", "drainedValue"},
	"moderate_min": {"intensityMinutes", "moderate"}, "vigorous_min": {"intensityMinutes", "vigorous"},
	"avg_respiration": {"respiration", "avgValue"}, "avg_spo2": {"pulseOx", "avgValue"},
	"lowest_spo2": {"pulseOx", "minValue"},
}

// buildDays layers usersummary under dailysummaries v2: where both report a
// field, v2 wins. intensity_min counts vigorous minutes twice, as Garmin does
// for the weekly intensity-minutes goal.
func buildDays(db *store.DB) (*rowset, error) {
	rs := newRowset()
	apply := func(date string, src any, fields dayFields) {
		rs.set(date, "date", date)
		for col, path := range fields {
			rs.set(date, col, num(src, path...))
		}
	}
	us, err := load(db, "user_summary")
	if err != nil {
		return nil, err
	}
	for _, r := range us {
		apply(dateOf(r.body, r.key, "calendarDate"), r.body, userSummaryFields)
	}
	v2, err := load(db, "daily_summaries_v2")
	if err != nil {
		return nil, err
	}
	for _, r := range v2 {
		for _, d := range list(r.body, "data") {
			if date := dateOf(d, "", "calendarDate"); date != "" {
				apply(date, d, v2Fields)
			}
		}
	}
	for date := range rs.rows {
		mod, vig := rs.get(date, "moderate_min"), rs.get(date, "vigorous_min")
		if mod == nil && vig == nil {
			continue
		}
		total := 0.0
		if f, ok := mod.(float64); ok {
			total += f
		}
		if f, ok := vig.(float64); ok {
			total += 2 * f
		}
		rs.set(date, "intensity_min", total)
	}
	return rs, nil
}
