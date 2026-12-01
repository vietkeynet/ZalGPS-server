// SPDX-License-Identifier: Apache-2.0
// Package gt06 contains parser-only GT06 framing primitives.
package gt06

import (
	"errors"
	"io"
	"time"

	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

var ErrNoFix = errors.New("GT06 position has no GPS fix")

// Codec adapts fixed GPS 0x12 frames to the normalized ingest position.
type Codec struct{}

func (Codec) Read(r io.Reader) (ingest.Position, error) {
	frame, _, err := ReadFrame(r, MaxFrameBytes)
	if err != nil {
		return ingest.Position{}, err
	}
	decoded, err := DecodePosition(frame)
	if err != nil {
		return ingest.Position{}, err
	}
	if !decoded.HasFix {
		return ingest.Position{}, ErrNoFix
	}
	ts := decoded.Timestamp
	signLat, signLon := 1.0, 1.0
	if !decoded.North {
		signLat = -1
	}
	if !decoded.East {
		signLon = -1
	}
	latitude, longitude := 0.0, 0.0
	if decoded.LatitudeRaw != 0 {
		latitude = signLat * float64(decoded.LatitudeRaw) * (180.0 / 30_000_000.0)
	}
	if decoded.LongitudeRaw != 0 {
		longitude = signLon * float64(decoded.LongitudeRaw) * (360.0 / 60_000_000.0)
	}
	speed := float64(decoded.Speed)
	return ingest.Position{
		FixTime:   time.Date(2000+int(ts[0]), time.Month(ts[1]), int(ts[2]), int(ts[3]), int(ts[4]), int(ts[5]), 0, time.UTC),
		Latitude:  &latitude,
		Longitude: &longitude,
		SpeedKPH:  &speed,
	}, nil
}
