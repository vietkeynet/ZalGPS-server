// SPDX-License-Identifier: Apache-2.0
package protocol

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"testing"
	"time"

	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
	"github.com/vietkeynet/ZalGPS-server/v2/internal/protocol/gt06"
)

type fixtureStore struct {
	calls     int
	inserted  bool
	positions []ingest.Position
	keys      [][32]byte
	received  []time.Time
	err       error
}

func (s *fixtureStore) Accept(_ context.Context, key [32]byte, position ingest.Position, received time.Time) (bool, error) {
	s.calls++
	s.positions = append(s.positions, position)
	s.keys = append(s.keys, key)
	s.received = append(s.received, received)
	return s.inserted, s.err
}

func (*fixtureStore) Latest(context.Context, [32]byte) (ingest.Record, error) {
	return ingest.Record{}, nil
}

type fragmentedReader struct {
	r   *bytes.Reader
	max int
}

func (r fragmentedReader) Read(p []byte) (int, error) {
	if len(p) > r.max {
		p = p[:r.max]
	}
	return r.r.Read(p)
}

type positionCodec struct{ position ingest.Position }

func (c positionCodec) Read(io.Reader) (ingest.Position, error) { return c.position, nil }

func fixtureFrame(lat, lon int64, fixTime time.Time) []byte {
	body := make([]byte, 24)
	binary.BigEndian.PutUint64(body[:8], uint64(lat))
	binary.BigEndian.PutUint64(body[8:16], uint64(lon))
	binary.BigEndian.PutUint64(body[16:], uint64(fixTime.UnixMilli()))
	frame := make([]byte, 2+len(body)+1)
	binary.BigEndian.PutUint16(frame[:2], uint16(len(body)))
	copy(frame[2:], body)
	for _, b := range body {
		frame[len(frame)-1] ^= b
	}
	return frame
}

func TestSessionFragmentedCoalescedAndDurableACK(t *testing.T) {
	firstTime := time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC)
	secondTime := firstTime.Add(time.Minute)
	receivedAt := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	first := fixtureFrame(1000000, -2000000, firstTime)
	second := fixtureFrame(3000000, 4000000, secondTime)
	stream := append(append([]byte{}, first...), second...)
	reader := fragmentedReader{bytes.NewReader(stream), 1}
	store := &fixtureStore{inserted: true}
	key := [32]byte{1, 2, 3}
	s := Session{Codec: SyntheticCodec{}, Store: store, Key: key, ReceivedAt: func() time.Time { return receivedAt }}
	for i := range 2 {
		ack, err := s.Accept(context.Background(), reader)
		if err != nil || ack.Status != AcceptAccepted {
			t.Fatalf("ack=%v err=%v", ack, err)
		}
		position := store.positions[i]
		wantTime, wantLat, wantLon := firstTime, 1.0, -2.0
		if i == 1 {
			wantTime, wantLat, wantLon = secondTime, 3.0, 4.0
		}
		if !position.FixTime.Equal(wantTime) || *position.Latitude != wantLat || *position.Longitude != wantLon {
			t.Fatalf("position[%d]=%+v", i, position)
		}
		if store.keys[i] != key || !store.received[i].Equal(receivedAt) {
			t.Fatalf("accept args[%d]: key=%v received=%v", i, store.keys[i], store.received[i])
		}
	}
	if store.calls != 2 || reader.r.Len() != 0 {
		t.Fatalf("accept calls=%d remaining bytes=%d", store.calls, reader.r.Len())
	}
}

func TestSessionDuplicateErrorAndInvalidFramesDenyACK(t *testing.T) {
	ctx := context.Background()
	store := &fixtureStore{inserted: false}
	s := Session{Codec: SyntheticCodec{}, Store: store}
	frame := fixtureFrame(1, 2, time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC))
	ack, err := s.Accept(ctx, bytes.NewReader(frame))
	if err != nil || ack.Status != AcceptDuplicate {
		t.Fatalf("duplicate ack=%v err=%v", ack, err)
	}
	store.inserted, store.err = true, errors.New("durable accept failed")
	ack, err = s.Accept(ctx, bytes.NewReader(frame))
	if err == nil || ack.Status != 0 {
		t.Fatalf("error ack=%v err=%v", ack, err)
	}
	store.err = nil
	bad := append([]byte(nil), frame...)
	bad[len(bad)-1] ^= 1
	ack, err = s.Accept(ctx, bytes.NewReader(bad))
	if !errors.Is(err, ErrInvalidFrame) || ack.Status != 0 {
		t.Fatalf("checksum ack=%v err=%v", ack, err)
	}
	ack, err = s.Accept(ctx, bytes.NewReader(frame[:5]))
	if !errors.Is(err, io.ErrUnexpectedEOF) || ack.Status != 0 {
		t.Fatalf("truncated ack=%v err=%v", ack, err)
	}
	if store.calls != 2 {
		t.Fatalf("invalid frames reached store: calls=%d", store.calls)
	}
}

func TestSessionRejectsInvalidCodecPositions(t *testing.T) {
	received := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	lat, lon, speed := 1.0, 2.0, 10.0
	valid := ingest.Position{FixTime: received, Latitude: &lat, Longitude: &lon, SpeedKPH: &speed}
	cases := []struct {
		name   string
		mutate func(*ingest.Position)
	}{
		{"zero timestamp", func(p *ingest.Position) { p.FixTime = time.Time{} }},
		{"old timestamp", func(p *ingest.Position) { p.FixTime = time.Date(1999, 12, 31, 23, 59, 59, 0, time.UTC) }},
		{"future timestamp", func(p *ingest.Position) { p.FixTime = received.Add(5*time.Minute + time.Nanosecond) }},
		{"missing latitude", func(p *ingest.Position) { p.Latitude = nil }},
		{"invalid coordinate", func(p *ingest.Position) { value := 91.0; p.Latitude = &value }},
		{"non-finite coordinate", func(p *ingest.Position) { value := math.NaN(); p.Longitude = &value }},
		{"invalid speed", func(p *ingest.Position) { value := 1001.0; p.SpeedKPH = &value }},
		{"non-finite speed", func(p *ingest.Position) { value := math.Inf(1); p.SpeedKPH = &value }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			position := valid
			tc.mutate(&position)
			store := &fixtureStore{inserted: true}
			session := Session{Codec: positionCodec{position}, Store: store, ReceivedAt: func() time.Time { return received }}
			ack, err := session.Accept(context.Background(), bytes.NewReader(nil))
			if !errors.Is(err, ErrInvalidPosition) || ack.Status != 0 || store.calls != 0 {
				t.Fatalf("ack=%v err=%v store calls=%d", ack, err, store.calls)
			}
		})
	}
}

func TestGT06SessionAcceptsDuplicateAndRejectsNoFixOrStoreError(t *testing.T) {
	frame := gt06FrameFixture()
	key := [32]byte{9, 8, 7}
	received := time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)
	store := &fixtureStore{inserted: true}
	session := Session{Codec: gt06.Codec{}, Store: store, Key: key, ReceivedAt: func() time.Time { return received }}
	ack, err := session.Accept(context.Background(), bytes.NewReader(frame))
	if err != nil || ack.Status != AcceptAccepted || store.calls != 1 || store.keys[0] != key {
		t.Fatalf("accepted ack=%v err=%v calls=%d", ack, err, store.calls)
	}
	if got := store.positions[0].FixTime; !got.Equal(time.Date(2024, 2, 29, 23, 59, 58, 0, time.UTC)) {
		t.Fatalf("stored fix time = %v", got)
	}
	store.inserted = false
	ack, err = session.Accept(context.Background(), bytes.NewReader(frame))
	if err != nil || ack.Status != AcceptDuplicate {
		t.Fatalf("duplicate ack=%v err=%v", ack, err)
	}
	noFix := append([]byte(nil), frame...)
	course := binary.BigEndian.Uint16(noFix[20:22]) &^ 0x1000
	binary.BigEndian.PutUint16(noFix[20:22], course)
	binary.BigEndian.PutUint16(noFix[32:34], gt06CRC(noFix[2:32]))
	ack, err = session.Accept(context.Background(), bytes.NewReader(noFix))
	if !errors.Is(err, gt06.ErrNoFix) || ack.Status != 0 || store.calls != 2 {
		t.Fatalf("no-fix ack=%v err=%v calls=%d", ack, err, store.calls)
	}
	store.err = errors.New("durable accept failed")
	ack, err = session.Accept(context.Background(), bytes.NewReader(frame))
	if err == nil || ack.Status != 0 || store.calls != 3 {
		t.Fatalf("store error ack=%v err=%v calls=%d", ack, err, store.calls)
	}
}

func gt06FrameFixture() []byte {
	frame := []byte{0x78, 0x78, 0x1f, 0x12, 0x24, 0x02, 0x1d, 0x17, 0x3b, 0x3a, 0xc5, 0x05, 0xf5, 0xe1, 0x00, 0x0b, 0x71, 0xb0, 0x00, 0x2a, 0x14, 0x74, 0x01, 0x34, 0x02, 0x12, 0x34, 0x01, 0x02, 0x03, 0xab, 0xcd, 0, 0, 0x0d, 0x0a}
	binary.BigEndian.PutUint16(frame[32:34], gt06CRC(frame[2:32]))
	return frame
}

func gt06CRC(data []byte) uint16 {
	crc := uint16(0xffff)
	for _, b := range data {
		crc ^= uint16(b)
		for range 8 {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0x8408
			} else {
				crc >>= 1
			}
		}
	}
	return ^crc
}

func TestCommandsDeniedByDefault(t *testing.T) {
	response, err := (Session{}).CommandResponse([]byte("synthetic command"))
	if !errors.Is(err, ErrCommandDenied) || response != nil {
		t.Fatalf("response=%v err=%v", response, err)
	}
}

// SyntheticCodec is a fixture-only 2-byte big-endian length, 24-byte body
// (position integers and Unix-millisecond fix time), and XOR checksum over body.
type SyntheticCodec struct{}

func (SyntheticCodec) Read(r io.Reader) (ingest.Position, error) {
	var header [2]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return ingest.Position{}, err
	}
	length := int(binary.BigEndian.Uint16(header[:]))
	if length != 24 {
		return ingest.Position{}, ErrInvalidFrame
	}
	body, err := ReadFrameBody(r, length, 24)
	if err != nil {
		return ingest.Position{}, err
	}
	var checksum [1]byte
	if _, err := io.ReadFull(r, checksum[:]); err != nil {
		return ingest.Position{}, err
	}
	var actual byte
	for _, b := range body {
		actual ^= b
	}
	if actual != checksum[0] {
		return ingest.Position{}, ErrInvalidFrame
	}
	latitude := float64(int64(binary.BigEndian.Uint64(body[:8]))) / 1e6
	longitude := float64(int64(binary.BigEndian.Uint64(body[8:16]))) / 1e6
	fixTime := time.UnixMilli(int64(binary.BigEndian.Uint64(body[16:]))).UTC()
	if latitude < -90 || latitude > 90 || longitude < -180 || longitude > 180 || fixTime.Before(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) {
		return ingest.Position{}, ErrInvalidFrame
	}
	return ingest.Position{FixTime: fixTime, Latitude: &latitude, Longitude: &longitude}, nil
}

func TestSessionCanonicalPositionAndCanceledContext(t *testing.T) {
	received := time.Date(2025, 1, 1, 1, 0, 0, 123456789, time.FixedZone("offset", 3600))
	negZero := math.Copysign(0, -1)
	lon := 0.0
	speed := math.Copysign(0, -1)
	p := ingest.Position{FixTime: received.Add(-time.Hour), Latitude: &negZero, Longitude: &lon, SpeedKPH: &speed}
	store := &fixtureStore{inserted: true}
	session := Session{Codec: positionCodec{p}, Store: store, ReceivedAt: func() time.Time { return received }}
	ack, err := session.Accept(context.Background(), bytes.NewReader(nil))
	if err != nil || ack.Status != AcceptAccepted {
		t.Fatalf("ack=%v err=%v", ack, err)
	}
	got := store.positions[0]
	if got.FixTime.Location() != time.UTC || got.FixTime.Nanosecond() != 123456000 || math.Signbit(*got.Latitude) || math.Signbit(*got.SpeedKPH) || store.received[0].Location() != time.UTC {
		t.Fatalf("noncanonical position: %+v", got)
	}
	if !math.Signbit(negZero) || !math.Signbit(speed) {
		t.Fatal("codec-owned data mutated")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ack, err = session.Accept(ctx, bytes.NewReader(nil))
	if !errors.Is(err, context.Canceled) || ack.Status != 0 || store.calls != 1 {
		t.Fatalf("canceled request ack=%v err=%v calls=%d", ack, err, store.calls)
	}
}
