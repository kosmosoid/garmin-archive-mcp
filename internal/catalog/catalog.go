// Package catalog describes the Garmin Personal API endpoints that are synced
// and how to split a date range into requests.
package catalog

import (
	"net/url"
)

// Kind is the request granularity of an endpoint.
type Kind int

const (
	// Static endpoints take no dates; one request fetches everything.
	Static Kind = iota
	// Daily endpoints are requested once per calendar day.
	Daily
	// Ranged endpoints are requested for a date range of at most MaxDays days.
	Ranged
)

// Endpoint describes one syncable API endpoint.
type Endpoint struct {
	Name    string
	Kind    Kind
	MaxDays int // maximum inclusive span for Ranged; 1 for Daily; 0 for Static
	// Request builds the path and query. Static endpoints ignore the dates;
	// Daily endpoints use from only.
	Request func(from, to Date) (path string, q url.Values)
	// WomensHealth endpoints are synced only when the account uses menstrual
	// cycle tracking (the syncer probes for it).
	WomensHealth bool
}

// RawKey returns the key under which a response for (from, to) is archived:
// "-" for Static, the date for Daily, "from..to" for Ranged.
func (e Endpoint) RawKey(from, to Date) string {
	switch e.Kind {
	case Static:
		return "-"
	case Daily:
		return from.String()
	default:
		return from.String() + ".." + to.String()
	}
}

func static(name, path string, q url.Values) Endpoint {
	return Endpoint{Name: name, Kind: Static, Request: func(_, _ Date) (string, url.Values) { return path, q }}
}

// dailyPath builds a Daily endpoint whose date is the last path segment.
func dailyPath(name, prefix string, extra url.Values) Endpoint {
	return Endpoint{Name: name, Kind: Daily, MaxDays: 1, Request: func(from, _ Date) (string, url.Values) {
		return prefix + from.String(), extra
	}}
}

// dailyQuery builds a Daily endpoint whose date is a query parameter.
func dailyQuery(name, path, param string) Endpoint {
	return Endpoint{Name: name, Kind: Daily, MaxDays: 1, Request: func(from, _ Date) (string, url.Values) {
		return path, url.Values{param: {from.String()}}
	}}
}

func womensHealth(e Endpoint) Endpoint {
	e.WomensHealth = true
	return e
}

// ByName returns the endpoint called name.
func ByName(name string) (Endpoint, bool) {
	for _, e := range All {
		if e.Name == name {
			return e, true
		}
	}
	return Endpoint{}, false
}

func rangedPath(name, prefix string, maxDays int) Endpoint {
	return Endpoint{Name: name, Kind: Ranged, MaxDays: maxDays, Request: func(from, to Date) (string, url.Values) {
		return prefix + from.String() + "/" + to.String(), nil
	}}
}

func rangedQuery(name, path string, maxDays int, extra url.Values) Endpoint {
	return Endpoint{Name: name, Kind: Ranged, MaxDays: maxDays, Request: func(from, to Date) (string, url.Values) {
		q := url.Values{"startDate": {from.String()}, "endDate": {to.String()}}
		for k, v := range extra {
			q[k] = v
		}
		return path, q
	}}
}

// All lists every synced endpoint except activities. Ranges documented by the
// API: steps/stress 28, hydration/body battery 31, dailysummaries v2 365,
// weight 364. The span of hrv_range, vo2max and wellness_activities is not
// documented; 31 is assumed and must be lowered here if the API rejects it.
var All = []Endpoint{
	static("profile", "/userprofile-service/userprofile/settings", nil),
	static("hr_zones", "/biometric-service/heartRateZones/v2", nil),
	static("activity_types", "/activity-service/activity/activityTypes/simple", nil),

	// The API documents up to a year, but answers HTTP 500 to year-long ranges (seen 2026-12-09).
	rangedQuery("daily_summaries_v2", "/usersummary-service/v2/dailysummaries", 31, nil),
	dailyQuery("user_summary", "/usersummary-service/usersummary/daily", "calendarDate"),
	dailyQuery("sleep", "/sleep-service/sleep/dailySleep", "date"),
	dailyPath("hrv", "/hrv-service/hrv/", nil),
	rangedPath("hrv_range", "/hrv-service/hrv/daily/", 31),
	dailyQuery("heart_rate", "/wellness-service/wellness/dailyHeartRate", "date"),
	rangedQuery("body_battery", "/wellness-service/wellness/bodyBattery/reports/daily", 31, nil),
	rangedPath("stress", "/usersummary-service/stats/stress/daily/", 28),
	rangedPath("steps", "/usersummary-service/stats/steps/daily/", 28),
	rangedPath("hydration", "/usersummary-service/stats/hydration/daily/", 31),
	dailyPath("spo2", "/wellness-service/wellness/daily/spo2acclimation/", nil),
	rangedPath("vo2max", "/metrics-service/metrics/maxmet/daily/", 31),
	rangedPath("weight", "/weight-service/weight/all/", 364),
	// fullHistoryScan=false: only the 28 days up to the date are considered,
	// so each day's response reflects that day.
	dailyPath("fitness_age", "/fitnessage-service/fitnessage/v2/", url.Values{"fullHistoryScan": {"false"}}),
	dailyPath("nutrition", "/nutrition-service/food/logs/", nil),
	womensHealth(dailyPath("menstrual_summary", "/periodichealth-service/menstrualcycle/summary/", nil)),
	womensHealth(dailyPath("menstrual_day", "/periodichealth-service/menstrualcycle/dayview/", nil)),
	rangedPath("wellness_activities", "/wellnessactivity-service/activity/summary/range/", 31),
}

// Chunks splits [from, to] into inclusive ranges of at most MaxDays days,
// newest first. Static endpoints yield one chunk; empty if to is before from.
func Chunks(e Endpoint, from, to Date) [][2]Date {
	if to.Before(from) {
		return nil
	}
	if e.Kind == Static {
		return [][2]Date{{from, to}}
	}
	n := e.MaxDays
	if n < 1 {
		n = 1
	}
	var out [][2]Date
	for end := to; !end.Before(from); {
		start := end.AddDays(-(n - 1))
		if start.Before(from) {
			start = from
		}
		out = append(out, [2]Date{start, end})
		end = start.AddDays(-1)
	}
	return out
}
