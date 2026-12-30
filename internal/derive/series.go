package derive

import (
	"context"
	"database/sql"
	"encoding/json"
)

var seriesTable = table{name: "series", cols: []string{"metric", "ts_utc", "value"},
	docs: map[string]string{
		"metric": "Series name: hr (beats per minute), body_battery (0-100), spo2 (percent). Stress and respiration are reserved but not filled. Part of the primary key.",
		"ts_utc": "Sample time, RFC3339 UTC. Part of the primary key.",
		"value":  "Sample value in the unit given by metric.",
	}, fill: fillSeries}

// fillSeries flattens intraday arrays of [epoch_ms, value, ...] rows into
// (metric, ts_utc, value). Sources: heart_rate (hr), body_battery
// (body_battery), spo2 (spo2). No catalog endpoint carries intraday stress or
// respiration, so those metrics stay empty.
//
// Raw rows are processed one at a time, oldest fetch first, and every sample
// is written with INSERT OR REPLACE, so memory stays bounded by one body and
// the most recently fetched version of a sample wins.
func fillSeries(ctx context.Context, tx *sql.Tx) error {
	stmt, err := tx.PrepareContext(ctx, "INSERT OR REPLACE INTO series(metric, ts_utc, value) VALUES(?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	add := func(metric string, rows []any) error {
		for _, row := range rows {
			pair, _ := row.([]any)
			if len(pair) < 2 {
				continue
			}
			ts, _ := pair[0].(float64)
			v, ok := pair[1].(float64)
			if !ok || ts == 0 {
				continue
			}
			if _, err := stmt.ExecContext(ctx, metric, msUTC(ts), v); err != nil {
				return err
			}
		}
		return nil
	}
	sources := []struct {
		endpoint string
		apply    func(body any) error
	}{
		{"heart_rate", func(b any) error { return add("hr", list(b, "heartRateValues")) }},
		{"body_battery", func(b any) error {
			days, _ := b.([]any)
			for _, d := range days {
				if err := add("body_battery", list(d, "bodyBatteryValuesArray")); err != nil {
					return err
				}
			}
			return nil
		}},
		{"spo2", func(b any) error {
			// Single readings are finer than hourly averages; use them when present.
			if single := list(b, "spO2SingleValues"); len(single) > 0 {
				return add("spo2", single)
			}
			return add("spo2", list(b, "spO2HourlyAverages"))
		}},
	}
	for _, s := range sources {
		err := streamRaw(ctx, tx, s.endpoint, s.apply)
		if err != nil {
			return err
		}
	}
	return nil
}

// streamRaw calls fn with each decoded latest non-empty version of endpoint,
// oldest fetch first (then by key), loading one body at a time. Bodies that
// are not valid JSON are skipped.
func streamRaw(ctx context.Context, tx *sql.Tx, endpoint string, fn func(body any) error) error {
	var keys []string
	rows, err := tx.QueryContext(ctx, "SELECT key FROM raw_latest_nonempty WHERE endpoint=? ORDER BY fetched_at, key", endpoint)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, k)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range keys {
		var body string
		err := tx.QueryRowContext(ctx, "SELECT body_json FROM raw_latest_nonempty WHERE endpoint=? AND key=?", endpoint, k).Scan(&body)
		if err != nil {
			return err
		}
		var v any
		if json.Unmarshal([]byte(body), &v) != nil {
			continue
		}
		if err := fn(v); err != nil {
			return err
		}
	}
	return nil
}
