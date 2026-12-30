package mcpserver

import (
	"testing"
	"time"
)

func syntheticRecords(n int) []obj {
	base := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	recs := make([]obj, n)
	for i := range recs {
		recs[i] = obj{"ts_utc": base.Add(time.Duration(i) * time.Second).Format(time.RFC3339), "hr": int64(100 + i%50)}
	}
	return recs
}

func TestThinRecords_CapAndTruncated(t *testing.T) {
	recs := syntheticRecords(5000)
	out, trunc, skipped := thinRecords(recs, 1, maxRecords)
	if len(out) != 2000 || !trunc || skipped != 0 {
		t.Fatalf("every_s=1: got %d rows truncated=%v skipped=%d", len(out), trunc, skipped)
	}
	out, trunc, _ = thinRecords(recs, 10, maxRecords)
	if len(out) != 500 || trunc {
		t.Fatalf("every_s=10: got %d rows truncated=%v", len(out), trunc)
	}
	if out[0]["ts_utc"] != recs[0]["ts_utc"] || out[1]["ts_utc"] != recs[10]["ts_utc"] {
		t.Fatalf("unexpected spacing: %v %v", out[0]["ts_utc"], out[1]["ts_utc"])
	}
}

func TestThinRecords_SkipsBadTimestamps(t *testing.T) {
	recs := syntheticRecords(3)
	recs[1] = obj{"hr": int64(1)} // NULL ts_utc is omitted by queryMaps
	recs[2]["ts_utc"] = "garbage"
	out, _, skipped := thinRecords(recs, 1, maxRecords)
	if len(out) != 1 || skipped != 2 {
		t.Fatalf("got %d rows, skipped %d", len(out), skipped)
	}
}
