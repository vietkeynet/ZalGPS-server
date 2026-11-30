// SPDX-License-Identifier: Apache-2.0
// Package protocol provides bounded primitives for protocol codecs. It opens no listeners.
package protocol

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

var ErrInvalidFrame = errors.New("invalid protocol frame")
var ErrInvalidPosition = errors.New("invalid protocol position")
var ErrCommandDenied = errors.New("protocol commands are disabled")

// Codec validates a bounded header before body allocation, then validates checksum
// before decoding. Wire layout remains the responsibility of each codec.
type Codec interface {
	Read(io.Reader) (ingest.Position, error)
}

// Session requires a trusted caller-supplied credential hash. Store.Accept owns
// device authentication and durable acceptance. Transport owns deadlines,
// connection limits and wire-specific ACK encoding; this is not a listener.
type Session struct {
	Codec      Codec
	Store      ingest.Store
	Key        [32]byte
	ReceivedAt func() time.Time
}

type AcceptStatus uint8

const (
	AcceptAccepted AcceptStatus = iota + 1
	AcceptDuplicate
)

// ACK is produced only after Store.Accept returns successfully.
type ACK struct {
	Status AcceptStatus
}

// normalizePosition uses the same canonical time, signed-zero and optional-field
// semantics as the accepted HTTP telemetry path. It never mutates codec-owned data.
func normalizePosition(p ingest.Position, received time.Time) (*ingest.Position, error) {
	if p.Latitude == nil || p.Longitude == nil {
		return nil, ErrInvalidPosition
	}
	normalized, err := ingest.ValidateAndNormalize(&ingest.TelemetryEnvelope{Version: ingest.CurrentEnvelopeVersion, FixTime: p.FixTime, Latitude: *p.Latitude, Longitude: *p.Longitude, SpeedKPH: p.SpeedKPH}, received)
	if err != nil {
		return nil, ErrInvalidPosition
	}
	return normalized, nil
}

func (s *Session) Accept(ctx context.Context, r io.Reader) (ACK, error) {
	if s.Codec == nil || s.Store == nil {
		return ACK{}, ErrInvalidFrame
	}
	position, err := s.Codec.Read(r)
	if err != nil {
		return ACK{}, err
	}
	received := time.Now()
	if s.ReceivedAt != nil {
		received = s.ReceivedAt()
	}
	received = received.UTC()
	normalized, err := normalizePosition(position, received)
	if err != nil {
		return ACK{}, err
	}
	if err := ctx.Err(); err != nil {
		return ACK{}, err
	}
	inserted, err := s.Store.Accept(ctx, s.Key, *normalized, received)
	if err != nil {
		return ACK{}, err
	}
	if inserted {
		return ACK{Status: AcceptAccepted}, nil
	}
	return ACK{Status: AcceptDuplicate}, nil
}

// CommandResponse returns no response for every command; commands are deny-by-default.
func (Session) CommandResponse([]byte) ([]byte, error) { return nil, ErrCommandDenied }
