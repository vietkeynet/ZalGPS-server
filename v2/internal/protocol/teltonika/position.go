// SPDX-License-Identifier: Apache-2.0
package teltonika

import (
	"errors"
	"time"

	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

var ErrNoFix = errors.New("Codec 8 record has no GPS fix")
var ErrInvalidPosition = errors.New("invalid Codec 8 position")

// NormalizePosition is a position-only projection, not a device authorization,
// batch persistence or wire-ACK path. Keep the decoded Record for IO/metadata
// consumers. Codec 8 can retain last-known coordinates when GPS fix is lost;
// zero satellites must not produce a fresh position. See the Teltonika Codec
// wiki and the legacy TeltonikaProtocolDecoder for coordinate and speed units.
func NormalizePosition(record Record, received time.Time) (ingest.Position, error) {
	if record.Satellites == 0 {
		return ingest.Position{}, ErrNoFix
	}
	if received.IsZero() {
		return ingest.Position{}, ErrInvalidPosition
	}
	speed := float64(record.Speed)
	position, err := ingest.ValidateAndNormalize(&ingest.TelemetryEnvelope{
		Version:   ingest.CurrentEnvelopeVersion,
		FixTime:   record.Timestamp,
		Latitude:  float64(record.Latitude) / 10_000_000,
		Longitude: float64(record.Longitude) / 10_000_000,
		SpeedKPH:  &speed,
	}, received.UTC())
	if err != nil {
		return ingest.Position{}, ErrInvalidPosition
	}
	return *position, nil
}
