package fitparse

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseZip_Sample(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fit", "sample.zip"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParseZip(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Records) == 0 || len(p.Laps) == 0 {
		t.Fatalf("records=%d laps=%d", len(p.Records), len(p.Laps))
	}
	var withPos, withHR int
	for _, r := range p.Records {
		if r.Lat != nil && r.Lon != nil {
			if *r.Lat < -90 || *r.Lat > 90 || *r.Lon < -180 || *r.Lon > 180 {
				t.Fatalf("lat/lon out of range: %v %v", *r.Lat, *r.Lon)
			}
			withPos++
		}
		if r.HR != nil {
			if *r.HR < 30 || *r.HR > 230 {
				t.Fatalf("hr %d", *r.HR)
			}
			withHR++
		}
	}
	if withPos == 0 || withHR == 0 {
		t.Fatalf("withPos=%d withHR=%d", withPos, withHR)
	}
	// The fixture's positions are a synthetic track starting near 0.01/0.01
	// degrees (scripts/gen_sample_fit.py); semicircles would be ~10^5 here.
	for _, r := range p.Records {
		if r.Lat != nil {
			if *r.Lat < 0.0099 || *r.Lat > 0.02 || *r.Lon < 0.0099 || *r.Lon > 0.02 {
				t.Fatalf("position %v %v is not on the synthetic track (or not in degrees)", *r.Lat, *r.Lon)
			}
			break
		}
	}
	if p.Laps[0].DistanceM == nil || p.Laps[0].StartUTC == nil {
		t.Fatalf("lap 0: %+v", p.Laps[0])
	}
}

func TestParseZip_CorruptReturnsError(t *testing.T) {
	for name, b := range map[string][]byte{"not a zip": []byte("garbage"), "empty": nil} {
		if _, err := ParseZip(b); err == nil {
			t.Fatalf("%s: no error", name)
		}
	}
}
