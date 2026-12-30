package derive

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/kosmosoid/garmin-archive-mcp/internal/config"
	"github.com/kosmosoid/garmin-archive-mcp/internal/fitparse"
	"github.com/kosmosoid/garmin-archive-mcp/internal/store"
)

var activityCols = []string{"id", "name", "type", "sub_type", "event_type", "start_utc", "start_local", "distance_m",
	"duration_s", "moving_s", "elapsed_s", "avg_speed_mps", "max_speed_mps", "avg_hr", "max_hr", "avg_cadence",
	"avg_power", "norm_power", "elev_gain_m", "elev_loss_m", "calories", "aerobic_te", "anaerobic_te", "tss",
	"intensity_factor", "has_fit", "deleted_in_garmin_at"}

var lapCols = []string{"activity_id", "idx", "start_utc", "duration_s", "distance_m", "avg_hr", "max_hr",
	"avg_speed_mps", "avg_power", "avg_cadence", "elev_gain_m"}

var recordCols = []string{"activity_id", "ts_utc", "lat", "lon", "alt_m", "hr", "speed_mps", "cadence", "power",
	"temp_c", "distance_m"}

var activitiesTable = table{name: "activities", cols: activityCols, docs: activityDocs, build: buildActivities}

// The lap and record tables are filled from FIT files by insertFIT, not from a rowset.
var activityLapsTable = table{name: "activity_laps", cols: lapCols, docs: lapDocs}
var activityRecordsTable = table{name: "activity_records", cols: recordCols, docs: recordDocs}

var activityDocs = map[string]string{
	"id":                   "Garmin activity id (text). Primary key; joins activity_laps.activity_id and activity_records.activity_id.",
	"name":                 "Activity title as shown in Garmin Connect.",
	"type":                 "Activity type key, e.g. running, walking, cycling.",
	"sub_type":             "Activity sub-type key (e.g. trail_running) when Garmin reports one; otherwise empty.",
	"event_type":           "Event type key, e.g. uncategorized, race, training.",
	"start_utc":            "Start time, RFC3339 UTC.",
	"start_local":          "Start time, local wall clock time YYYY-MM-DDTHH:MM:SS (no zone).",
	"distance_m":           "Total distance (metres).",
	"duration_s":           "Total duration as reported by Garmin (seconds).",
	"moving_s":             "Moving time (seconds).",
	"elapsed_s":            "Elapsed time including pauses (seconds).",
	"avg_speed_mps":        "Average speed (metres per second).",
	"max_speed_mps":        "Maximum speed (metres per second).",
	"avg_hr":               "Average heart rate (beats per minute).",
	"max_hr":               "Maximum heart rate (beats per minute).",
	"avg_cadence":          "Average cadence: steps per minute for running/walking, revolutions per minute for cycling.",
	"avg_power":            "Average power (watts).",
	"norm_power":           "Normalized power (watts).",
	"elev_gain_m":          "Total elevation gain (metres).",
	"elev_loss_m":          "Total elevation loss (metres).",
	"calories":             "Energy burned (kcal).",
	"aerobic_te":           "Aerobic training effect, 0-5.",
	"anaerobic_te":         "Anaerobic training effect, 0-5.",
	"tss":                  "Training stress score.",
	"intensity_factor":     "Intensity factor (normalized power / FTP).",
	"has_fit":              "1 when the FIT file was parsed and activity_laps/activity_records hold its data, else 0.",
	"deleted_in_garmin_at": "RFC3339 UTC time when the activity was found deleted in Garmin Connect (kept here as archived); empty when it still exists.",
}

var lapDocs = map[string]string{
	"activity_id":   "Activity id. Part of the primary key.",
	"idx":           "Lap number within the activity, starting at 0. Part of the primary key.",
	"start_utc":     "Lap start, RFC3339 UTC.",
	"duration_s":    "Lap timer time, pauses excluded (seconds).",
	"distance_m":    "Lap distance (metres).",
	"avg_hr":        "Average heart rate in the lap (beats per minute).",
	"max_hr":        "Maximum heart rate in the lap (beats per minute).",
	"avg_speed_mps": "Average speed in the lap (metres per second).",
	"avg_power":     "Average power in the lap (watts).",
	"avg_cadence":   "Average cadence in the lap (rpm; running cadence in FIT counts one leg, double it for steps per minute).",
	"elev_gain_m":   "Elevation gain in the lap (metres).",
}

var recordDocs = map[string]string{
	"activity_id": "Activity id. Part of the primary key.",
	"ts_utc":      "Sample time, RFC3339 UTC. Part of the primary key.",
	"lat":         "Latitude (degrees).",
	"lon":         "Longitude (degrees).",
	"alt_m":       "Altitude (metres above sea level).",
	"hr":          "Heart rate (beats per minute).",
	"speed_mps":   "Speed (metres per second).",
	"cadence":     "Cadence (rpm; running cadence in FIT counts one leg, double it for steps per minute).",
	"power":       "Power (watts).",
	"temp_c":      "Temperature (degrees Celsius).",
	"distance_m":  "Cumulative distance from the start (metres).",
}

// gmtLayout is how the API formats startTimeGMT / startTimeLocal.
const gmtLayout = "2006-01-02T15:04:05"

// garminTime parses "2006-01-02T15:04:05.0"-style strings; ok is false when s is not one.
func garminTime(s any) (time.Time, bool) {
	v, _ := s.(string)
	if len(v) < len(gmtLayout) {
		return time.Time{}, false
	}
	t, err := time.Parse(gmtLayout, v[:len(gmtLayout)])
	return t, err == nil
}

// buildActivities reads the latest version of every archived activity and
// marks the ones with a tombstone. has_fit starts at 0; insertFIT raises it.
func buildActivities(db *store.DB) (*rowset, error) {
	rs := newRowset()
	rows, err := load(db, "activity")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		b := r.body
		id := r.key
		set := func(col string, v any) { rs.set(id, col, v) }
		set("id", id)
		set("has_fit", int64(0))
		set("name", str(b, "activityName"))
		set("type", str(b, "activityTypeDTO", "typeKey"))
		set("sub_type", str(b, "subActivityTypeDTO", "typeKey"))
		set("event_type", str(b, "eventTypeDTO", "typeKey"))
		if t, ok := garminTime(at(b, "summaryDTO", "startTimeGMT")); ok {
			set("start_utc", t.Format(utcLayout))
		}
		if t, ok := garminTime(at(b, "summaryDTO", "startTimeLocal")); ok {
			set("start_local", t.Format(localLayout))
		}
		for col, key := range map[string]string{
			"distance_m": "distance", "duration_s": "duration", "moving_s": "movingDuration",
			"elapsed_s": "elapsedDuration", "avg_speed_mps": "averageSpeed", "max_speed_mps": "maxSpeed",
			"avg_hr": "averageHR", "max_hr": "maxHR", "avg_power": "averagePower", "norm_power": "normalizedPower",
			"elev_gain_m": "elevationGain", "elev_loss_m": "elevationLoss", "calories": "calories",
			"aerobic_te": "trainingEffect", "anaerobic_te": "anaerobicTrainingEffect",
			"tss": "trainingStressScore", "intensity_factor": "intensityFactor",
		} {
			set(col, num(b, "summaryDTO", key))
		}
		cad := num(b, "summaryDTO", "averageRunCadence")
		if cad == nil {
			cad = num(b, "summaryDTO", "averageBikeCadence")
		}
		set("avg_cadence", cad)
	}
	tomb, err := db.Query("SELECT id, deleted_in_garmin_at FROM activity_tombstones")
	if err != nil {
		return nil, err
	}
	defer tomb.Close()
	for tomb.Next() {
		var id, at string
		if err := tomb.Scan(&id, &at); err != nil {
			return nil, err
		}
		if rs.rows[id] != nil { // a tombstone without raw data has nothing to annotate
			rs.set(id, "deleted_in_garmin_at", at)
		}
	}
	return rs, tomb.Err()
}

var fitVersion = regexp.MustCompile(`^(\d+)\.(\d{8}T\d{6})\.zip$`)

// newestFIT returns the path of the newest FIT archive of an activity: the
// versioned file <id>.<yyyymmddThhmmss>.zip with the latest stamp, else
// <id>.zip. ok is false when there is none.
func newestFIT(dir, id string) (string, bool) {
	best, bestStamp := "", ""
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if m := fitVersion.FindStringSubmatch(e.Name()); m != nil && m[1] == id && m[2] > bestStamp {
			best, bestStamp = e.Name(), m[2]
		}
	}
	if best != "" {
		return filepath.Join(dir, best), true
	}
	primary := filepath.Join(dir, id+".zip")
	if _, err := os.Stat(primary); err == nil {
		return primary, true
	}
	return "", false
}

// fitParserVersion is stored with every fit_parsed marker; bump it when the
// FIT parsing or the lap/record columns change so that Rebuild re-parses.
const fitParserVersion = 1

// fitMarker identifies the FIT file an activity's laps and records came from.
type fitMarker struct {
	file          string
	size, mtimeNs int64
	parser        int
	ok            bool
}

func (m fitMarker) same(o fitMarker) bool {
	return m.file == o.file && m.size == o.size && m.mtimeNs == o.mtimeNs && m.parser == o.parser
}

// syncFIT brings activity_laps and activity_records in line with the newest
// FIT file of every activity row: an activity is (re)parsed only when that
// file differs from its fit_parsed marker (or full is set); rows of
// activities whose file or raw data disappeared are removed. has_fit is set
// from the markers. A missing or unreadable file leaves has_fit=0 and does
// not fail the rebuild.
func syncFIT(ctx context.Context, tx *sql.Tx, p config.Paths, activities *rowset, full bool) error {
	// Activities no longer in the archive lose their FIT rows.
	for _, q := range []string{
		"DELETE FROM activity_laps WHERE activity_id NOT IN (SELECT id FROM activities)",
		"DELETE FROM activity_records WHERE activity_id NOT IN (SELECT id FROM activities)",
		"DELETE FROM fit_parsed WHERE activity_id NOT IN (SELECT id FROM activities)",
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	markers := map[string]fitMarker{}
	rows, err := tx.QueryContext(ctx, "SELECT activity_id, file, size, mtime_ns, parser, ok FROM fit_parsed")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var m fitMarker
		var ok int
		if err := rows.Scan(&id, &m.file, &m.size, &m.mtimeNs, &m.parser, &ok); err != nil {
			rows.Close()
			return err
		}
		m.ok = ok != 0
		markers[id] = m
	}
	if err := rows.Close(); err != nil {
		return err
	}

	lapStmt, err := tx.PrepareContext(ctx, insertSQL(activityLapsTable))
	if err != nil {
		return err
	}
	defer lapStmt.Close()
	recStmt, err := tx.PrepareContext(ctx, insertSQL(activityRecordsTable))
	if err != nil {
		return err
	}
	defer recStmt.Close()
	clear := func(id string) error {
		for _, q := range []string{"DELETE FROM activity_laps WHERE activity_id=?", "DELETE FROM activity_records WHERE activity_id=?"} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return err
			}
		}
		return nil
	}

	ids := make([]string, 0, len(activities.rows))
	for id := range activities.rows {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		old, hadMarker := markers[id]
		path, found := newestFIT(p.FITDir, id)
		var cur fitMarker
		if found {
			if st, err := os.Stat(path); err == nil {
				cur = fitMarker{file: filepath.Base(path), size: st.Size(), mtimeNs: st.ModTime().UnixNano(), parser: fitParserVersion}
			} else {
				found = false
			}
		}
		if !found {
			if hadMarker {
				if err := clear(id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, "DELETE FROM fit_parsed WHERE activity_id=?", id); err != nil {
					return err
				}
			}
			continue
		}
		if hadMarker && !full && old.same(cur) {
			if old.ok {
				if _, err := tx.ExecContext(ctx, "UPDATE activities SET has_fit=1 WHERE id=?", id); err != nil {
					return err
				}
			}
			continue
		}
		if err := clear(id); err != nil {
			return err
		}
		parsed, err := parseFIT(path)
		cur.ok = err == nil
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: activity %s: FIT %s skipped: %v\n", id, filepath.Base(path), err)
		} else {
			for _, l := range parsed.Laps {
				if _, err := lapStmt.ExecContext(ctx, id, l.Idx, l.StartUTC, l.DurationS, l.DistanceM, l.AvgHR, l.MaxHR,
					l.AvgSpeedMps, l.AvgPower, l.AvgCadence, l.ElevGainM); err != nil {
					return fmt.Errorf("activity %s lap %d: %w", id, l.Idx, err)
				}
			}
			for _, r := range parsed.Records {
				// INSERT OR IGNORE: a repeated timestamp keeps its first sample.
				if _, err := recStmt.ExecContext(ctx, id, r.TsUTC, r.Lat, r.Lon, r.AltM, r.HR, r.SpeedMps, r.Cadence,
					r.Power, r.TempC, r.DistanceM); err != nil {
					return fmt.Errorf("activity %s record %s: %w", id, r.TsUTC, err)
				}
			}
			if _, err := tx.ExecContext(ctx, "UPDATE activities SET has_fit=1 WHERE id=?", id); err != nil {
				return err
			}
		}
		okI := 0
		if cur.ok {
			okI = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO fit_parsed(activity_id, file, size, mtime_ns, parser, ok) VALUES(?,?,?,?,?,?)
			ON CONFLICT(activity_id) DO UPDATE SET file=excluded.file, size=excluded.size, mtime_ns=excluded.mtime_ns,
			parser=excluded.parser, ok=excluded.ok`, id, cur.file, cur.size, cur.mtimeNs, cur.parser, okI); err != nil {
			return err
		}
	}
	return nil
}

// parseFIT parses one FIT archive; tests replace it to count calls.
var parseFIT = parseFile

func parseFile(path string) (fitparse.Parsed, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return fitparse.Parsed{}, err
	}
	return fitparse.ParseZip(b)
}

func insertSQL(t table) string {
	return fmt.Sprintf("INSERT OR IGNORE INTO %s(%s) VALUES(%s)", t.name, strings.Join(t.cols, ","),
		strings.TrimSuffix(strings.Repeat("?,", len(t.cols)), ","))
}
