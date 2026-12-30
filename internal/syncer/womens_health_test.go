package syncer

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"
)

const menstrualSummary = "/periodichealth-service/menstrualcycle/summary/"
const menstrualDay = "/periodichealth-service/menstrualcycle/dayview/"

// whFetcher answers menstrual summary requests with body.
func whFetcher(body string) *fakeFetcher {
	return &fakeFetcher{budget: 100000, resp: func(path string, _ url.Values) (int, []byte, error) {
		if strings.HasPrefix(path, menstrualSummary) || strings.HasPrefix(path, menstrualDay) {
			return 200, []byte(body), nil
		}
		return 0, nil, nil
	}}
}

func TestRun_WomensHealthDisabledSkipsEndpoints(t *testing.T) {
	db, p := newEnv(t)
	f := whFetcher(`{"calendarDate":"2026-12-09","cycleSummary":null}`)
	if res := Run(context.Background(), f, db, p, opts(today.AddDays(-40))); res.Err != nil {
		t.Fatal(res.Err)
	}
	if n := f.count(menstrualSummary); n == 0 || n > 4 {
		t.Errorf("probe requests = %d, want 1..4", n)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, menstrualSummary) {
			d := strings.TrimPrefix(c, menstrualSummary)
			if d < today.AddDays(-89).String() {
				t.Errorf("probe outside the last 90 days: %s", c)
			}
		}
	}
	if n := f.count(menstrualDay); n != 0 {
		t.Errorf("menstrual_day requested %d times while disabled", n)
	}
	if v, _, _ := db.Meta("womens_health_enabled"); v != "0" {
		t.Errorf("womens_health_enabled = %q", v)
	}
	if v, _, _ := db.Meta("womens_health_probed_at"); v != today.String() {
		t.Errorf("womens_health_probed_at = %q", v)
	}
	if _, ok, _ := db.GetState("menstrual_summary"); ok {
		t.Error("disabled endpoint must not be backfilled")
	}

	// Within 30 days: no new probe.
	f2 := whFetcher(`{}`)
	o := opts(today.AddDays(-40))
	o.Today = today.AddDays(29)
	o.Now = func() time.Time { return time.Date(2027, 1, 7, 12, 0, 0, 0, time.UTC) }
	Run(context.Background(), f2, db, p, o)
	if n := f2.count(menstrualSummary) + f2.count(menstrualDay); n != 0 {
		t.Errorf("re-probed after 29 days: %d requests", n)
	}
	// After 30 days the probe runs again and can switch the endpoints on.
	f3 := whFetcher(`{"cycleSummary":{"dayInCycle":5}}`)
	o.Today = today.AddDays(30)
	o.Now = func() time.Time { return time.Date(2027, 1, 8, 12, 0, 0, 0, time.UTC) }
	if res := Run(context.Background(), f3, db, p, o); res.Err != nil {
		t.Fatal(res.Err)
	}
	if v, _, _ := db.Meta("womens_health_enabled"); v != "1" {
		t.Errorf("after re-probe womens_health_enabled = %q", v)
	}
	if f3.count(menstrualDay+today.AddDays(30).String()) != 1 {
		t.Error("enabled: menstrual_day must be synced incrementally")
	}
}

func TestRun_WomensHealthEnabledSyncsEndpoints(t *testing.T) {
	db, p := newEnv(t)
	f := whFetcher(`{"cycleSummary":{"dayInCycle":5,"cycleLength":28}}`)
	if res := Run(context.Background(), f, db, p, opts(today.AddDays(-10))); res.Err != nil {
		t.Fatal(res.Err)
	}
	if v, _, _ := db.Meta("womens_health_enabled"); v != "1" {
		t.Errorf("womens_health_enabled = %q", v)
	}
	for _, d := range []string{"2026-12-09", "2026-12-08", "2026-12-07", "2026-12-01"} {
		if f.count(menstrualDay+d) != 1 {
			t.Errorf("menstrual_day %s requested %d times", d, f.count(menstrualDay+d))
		}
	}
	if st, ok, _ := db.GetState("menstrual_summary"); !ok || !st.Done {
		t.Errorf("menstrual_summary backfill state = %+v ok=%v", st, ok)
	}
	// The next run does not probe again.
	f2 := whFetcher(`{"cycleSummary":{"dayInCycle":6}}`)
	o := opts(today.AddDays(-10))
	o.Now = func() time.Time { return time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC) }
	Run(context.Background(), f2, db, p, o)
	if n := f2.count(menstrualSummary + "2026-11-09"); n != 0 {
		t.Errorf("probe repeated: %d", n)
	}
}
