package syncer

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/kosmosoid/garmin-archive-mcp/internal/catalog"
)

const (
	metaWomensHealth       = "womens_health_enabled"
	metaWomensHealthProbed = "womens_health_probed_at"
	// womensHealthReprobeDays is how often the probe is repeated.
	womensHealthReprobeDays = 30
	// womensHealthProbeSpan is the look-back window of the probe (days).
	womensHealthProbeSpan = 90
	// womensHealthProbeStep is the distance between probed days: four
	// requests (today, -30, -60, -89) sample the last 90 days.
	womensHealthProbeStep = 30
)

// womensHealth decides whether the women's health endpoints are synced. Once
// per 30 days it samples the menstrual summary over the last 90 days (at most
// four requests, archived like any response) and stores the outcome in meta.
// ok is false if the run was halted.
func (r *runner) womensHealth(ctx context.Context) (enabled, ok bool) {
	today := r.o.Today
	v, has, err := r.db.Meta(metaWomensHealth)
	if err != nil {
		r.res.Err, r.halt = err, true
		return false, false
	}
	if has {
		if s, _, err := r.db.Meta(metaWomensHealthProbed); err == nil {
			if d, err := catalog.ParseDate(s); err == nil && today.Before(d.AddDays(womensHealthReprobeDays)) {
				return v == "1", true
			}
		}
	}
	e, found := catalog.ByName("menstrual_summary")
	if !found {
		return false, true
	}
	enabled = false
	for back := 0; back < womensHealthProbeSpan; back += womensHealthProbeStep {
		d := today.AddDays(-back)
		if back+womensHealthProbeStep >= womensHealthProbeSpan {
			d = today.AddDays(-(womensHealthProbeSpan - 1))
		}
		path, q := e.Request(d, d)
		status, body, cont := r.fetchBody(ctx, e.Name, e.RawKey(d, d), path, q)
		if !cont {
			return false, false
		}
		if status == 200 && hasCycleData(body) {
			enabled = true
			break
		}
	}
	flag := "0"
	if enabled {
		flag = "1"
	}
	if err := r.db.SetMeta(metaWomensHealth, flag); err != nil {
		r.res.Err, r.halt = err, true
		return false, false
	}
	if err := r.db.SetMeta(metaWomensHealthProbed, today.String()); err != nil {
		r.res.Err, r.halt = err, true
		return false, false
	}
	return enabled, true
}

// hasCycleData reports whether a menstrual summary body holds any value
// besides dates: a number, true, or a non-empty string under a key that does
// not name a date. An account without cycle tracking answers with empty or
// null-only bodies.
func hasCycleData(body []byte) bool {
	var v any
	if json.Unmarshal(bytes.TrimSpace(body), &v) != nil {
		return false
	}
	var walk func(key string, v any) bool
	walk = func(key string, v any) bool {
		switch x := v.(type) {
		case map[string]any:
			for k, c := range x {
				if walk(k, c) {
					return true
				}
			}
		case []any:
			for _, c := range x {
				if walk(key, c) {
					return true
				}
			}
		case float64:
			return true
		case bool:
			return x
		case string:
			return x != "" && !strings.Contains(strings.ToLower(key), "date")
		}
		return false
	}
	return walk("", v)
}
