// SPDX-License-Identifier: Apache-2.0
package teltonika

import (
	"errors"
	"math"
	"testing"
	"time"
)

func TestNormalizePositionDecodedRecord(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 123_000_000, time.UTC)
	data := syntheticRecord(uint64(now.UnixMilli()))
	records, err := Decode(Frame{Codec: 8, Records: 1, Payload: data})
	if err != nil {
		t.Fatal(err)
	}
	p, err := NormalizePosition(records[0], now)
	if err != nil {
		t.Fatal(err)
	}
	if p.Latitude == nil || *p.Latitude != 45.6789012 || p.Longitude == nil || *p.Longitude != -12.3456789 || p.SpeedKPH == nil || *p.SpeedKPH != 88 || !p.FixTime.Equal(now) || p.FixTime.Location() != time.UTC {
		t.Fatalf("unexpected synthetic projection: %+v", p)
	}
}

func TestNormalizePositionBoundaries(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	base := Record{Timestamp: now, Satellites: 5, Latitude: -900_000_000, Longitude: 1_800_000_000}
	p, err := NormalizePosition(base, now)
	if err != nil || p.Latitude == nil || *p.Latitude != -90 || p.Longitude == nil || *p.Longitude != 180 || p.SpeedKPH == nil || *p.SpeedKPH != 0 {
		t.Fatalf("boundary/zero speed rejected: %v", err)
	}
	base.Latitude, base.Longitude = 0, 0
	p, err = NormalizePosition(base, now)
	if err != nil || p.Latitude == nil || *p.Latitude != 0 || p.Longitude == nil || *p.Longitude != 0 || math.Signbit(*p.Latitude) || math.Signbit(*p.Longitude) {
		t.Fatalf("zero coordinates rejected: %v", err)
	}
	base.Timestamp = now.Add(5 * time.Minute)
	if _, err := NormalizePosition(base, now); err != nil {
		t.Fatalf("inclusive future bound: %v", err)
	}
}

func TestNormalizePositionRejectsInvalidFix(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	valid := Record{Timestamp: now, Satellites: 8, Latitude: 12345678, Longitude: -23456789}
	cases := []struct {
		name   string
		change func(*Record)
		want   error
	}{
		{"stale last-known coordinates", func(r *Record) { r.Satellites = 0 }, ErrNoFix},
		{"no fix at origin", func(r *Record) { r.Satellites = 0; r.Latitude = 0; r.Longitude = 0 }, ErrNoFix},
		{"latitude high", func(r *Record) { r.Latitude = 900_000_001 }, ErrInvalidPosition},
		{"latitude low", func(r *Record) { r.Latitude = -900_000_001 }, ErrInvalidPosition},
		{"longitude high", func(r *Record) { r.Longitude = 1_800_000_001 }, ErrInvalidPosition},
		{"longitude low", func(r *Record) { r.Longitude = -1_800_000_001 }, ErrInvalidPosition},
		{"speed", func(r *Record) { r.Speed = 1001 }, ErrInvalidPosition},
		{"before 2000", func(r *Record) { r.Timestamp = time.Unix(0, 0) }, ErrInvalidPosition},
		{"future", func(r *Record) { r.Timestamp = now.Add(5*time.Minute + time.Millisecond) }, ErrInvalidPosition},
		{"overflow-range time", func(r *Record) { r.Timestamp = time.UnixMilli(math.MaxInt64) }, ErrInvalidPosition},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := valid
			tc.change(&r)
			p, err := NormalizePosition(r, now)
			if !errors.Is(err, tc.want) || p.Latitude != nil || p.Longitude != nil || p.SpeedKPH != nil || !p.FixTime.IsZero() {
				t.Fatalf("expected empty result and %v, got %+v, %v", tc.want, p, err)
			}
		})
	}
	if _, err := NormalizePosition(valid, time.Time{}); !errors.Is(err, ErrInvalidPosition) {
		t.Fatalf("zero receive timestamp: %v", err)
	}
}
