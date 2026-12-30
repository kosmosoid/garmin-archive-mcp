// Package fitparse extracts laps and per-second records from Garmin FIT
// activity files (as downloaded from Garmin Connect: a zip with one .fit).
package fitparse

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/filedef"
	"github.com/muktihari/fit/profile/mesgdef"
)

// maxFITSize bounds the unpacked FIT file, protecting against zip bombs.
const maxFITSize = 256 << 20

// Lap is one lap message. Nil fields were absent or invalid in the file.
type Lap struct {
	Idx         int
	StartUTC    *string // RFC3339 UTC
	DurationS   *float64
	DistanceM   *float64
	AvgHR       *int
	MaxHR       *int
	AvgSpeedMps *float64
	AvgPower    *int
	AvgCadence  *int
	ElevGainM   *int
}

// Record is one record message (a sample of the activity). Nil fields were
// absent or invalid in the file.
type Record struct {
	TsUTC     string   // RFC3339 UTC
	Lat, Lon  *float64 // degrees
	AltM      *float64
	HR        *int
	SpeedMps  *float64
	Cadence   *int
	Power     *int
	TempC     *int
	DistanceM *float64
}

// Parsed is the content of one FIT file.
type Parsed struct {
	Laps    []Lap
	Records []Record
}

// ParseZip decodes the first .fit file of a zip archive.
func ParseZip(b []byte) (Parsed, error) {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return Parsed{}, fmt.Errorf("open zip: %w", err)
	}
	for _, f := range zr.File {
		if !strings.EqualFold(".fit", f.Name[max(0, len(f.Name)-4):]) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return Parsed{}, fmt.Errorf("open %s: %w", f.Name, err)
		}
		defer rc.Close()
		data, err := io.ReadAll(io.LimitReader(rc, maxFITSize+1))
		if err != nil {
			return Parsed{}, fmt.Errorf("read %s: %w", f.Name, err)
		}
		if len(data) > maxFITSize {
			return Parsed{}, fmt.Errorf("%s: larger than %d bytes", f.Name, maxFITSize)
		}
		return parseFIT(data)
	}
	return Parsed{}, errors.New("no .fit file in zip")
}

func parseFIT(data []byte) (Parsed, error) {
	fit, err := decoder.New(bytes.NewReader(data)).Decode()
	if err != nil {
		return Parsed{}, fmt.Errorf("decode FIT: %w", err)
	}
	act := filedef.NewActivity(fit.Messages...)
	var p Parsed
	for i, l := range act.Laps {
		p.Laps = append(p.Laps, convertLap(i, l))
	}
	for _, r := range act.Records {
		if r.Timestamp.IsZero() {
			continue
		}
		p.Records = append(p.Records, convertRecord(r))
	}
	return p, nil
}

func utc(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func fl(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func u8(v uint8) *int {
	if v == basetype.Uint8Invalid {
		return nil
	}
	i := int(v)
	return &i
}

func u16(v uint16) *int {
	if v == basetype.Uint16Invalid {
		return nil
	}
	i := int(v)
	return &i
}

func i8(v int8) *int {
	if v == basetype.Sint8Invalid {
		return nil
	}
	i := int(v)
	return &i
}

// speed prefers the enhanced (32-bit) field and falls back to the plain one.
func speed(enhanced, plain float64) *float64 {
	if v := fl(enhanced); v != nil {
		return v
	}
	return fl(plain)
}

func convertLap(idx int, l *mesgdef.Lap) Lap {
	return Lap{
		Idx:         idx,
		StartUTC:    utc(l.StartTime),
		DurationS:   fl(l.TotalTimerTimeScaled()),
		DistanceM:   fl(l.TotalDistanceScaled()),
		AvgHR:       u8(l.AvgHeartRate),
		MaxHR:       u8(l.MaxHeartRate),
		AvgSpeedMps: speed(l.EnhancedAvgSpeedScaled(), l.AvgSpeedScaled()),
		AvgPower:    u16(l.AvgPower),
		AvgCadence:  u8(l.AvgCadence),
		ElevGainM:   u16(l.TotalAscent),
	}
}

func convertRecord(r *mesgdef.Record) Record {
	rec := Record{
		TsUTC:     *utc(r.Timestamp),
		AltM:      speed(r.EnhancedAltitudeScaled(), r.AltitudeScaled()),
		HR:        u8(r.HeartRate),
		SpeedMps:  speed(r.EnhancedSpeedScaled(), r.SpeedScaled()),
		Cadence:   u8(r.Cadence),
		Power:     u16(r.Power),
		TempC:     i8(r.Temperature),
		DistanceM: fl(r.DistanceScaled()),
	}
	if r.PositionLat != basetype.Sint32Invalid && r.PositionLong != basetype.Sint32Invalid {
		rec.Lat, rec.Lon = fl(r.PositionLatDegrees()), fl(r.PositionLongDegrees())
	}
	return rec
}
