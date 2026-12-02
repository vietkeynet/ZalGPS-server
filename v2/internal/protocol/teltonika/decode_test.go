package teltonika

import (
	"encoding/binary"
	"math"
	"testing"
	"time"
)

func syntheticRecord(timestamp uint64) []byte {
	b := make([]byte, 0, 64)
	put := func(n int, v uint64) {
		var data [8]byte
		binary.BigEndian.PutUint64(data[:], v)
		b = append(b, data[8-n:]...)
	}
	put(8, timestamp)
	b = append(b, 1)
	longitude := int32(-123456789)
	put(4, uint64(uint32(longitude)))
	put(4, uint64(uint32(456789012)))
	put(2, 321)
	put(2, 270)
	b = append(b, 9)
	put(2, 88)
	b = append(b, 4, 4)                         // event ID, total IO count
	b = append(b, 1, 7, 0xab)                   // 1-byte group
	b = append(b, 1, 2, 0x12, 0x34)             // 2-byte group
	b = append(b, 1, 1, 0x89, 0xab, 0xcd, 0xef) // 4-byte group
	b = append(b, 1, 1, 1, 2, 3, 4, 5, 6, 7, 8) // 8-byte group: count, ID, eight value bytes
	return b
}

func TestDecode(t *testing.T) {
	maxTime := uint64(math.MaxInt64)
	payload := append(syntheticRecord(0), syntheticRecord(maxTime)...)
	records, err := Decode(Frame{Codec: 0x08, Records: 2, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("records = %d", len(records))
	}
	r := records[0]
	if !r.Timestamp.Equal(time.Unix(0, 0).UTC()) || r.Priority != 1 || r.Longitude != -123456789 || r.Latitude != 456789012 || r.Altitude != 321 || r.Angle != 270 || r.Satellites != 9 || r.Speed != 88 {
		t.Fatalf("record fields = %+v", r)
	}
	if len(r.IO) != 4 {
		t.Fatalf("IO values = %+v", r.IO)
	}
	want := []IOValue{{7, 1, 0xab}, {2, 2, 0x1234}, {1, 4, 0x89abcdef}, {1, 8, 0x0102030405060708}}
	for i := range want {
		if r.IO[i] != want[i] {
			t.Fatalf("IO[%d] = %+v, want %+v", i, r.IO[i], want[i])
		}
	}
	if !records[1].Timestamp.Equal(time.UnixMilli(math.MaxInt64).UTC()) {
		t.Fatalf("max timestamp = %v", records[1].Timestamp)
	}
}

func TestDecodePreservesZeroGPSValues(t *testing.T) {
	b := syntheticRecord(1)
	clear(b[9:24])
	records, err := Decode(Frame{Codec: 8, Records: 1, Payload: b})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("records = %d, want 1", len(records))
	}
	r := records[0]
	if r.Longitude != 0 || r.Latitude != 0 || r.Altitude != 0 || r.Angle != 0 || r.Satellites != 0 || r.Speed != 0 {
		t.Fatalf("GPS values = %+v, want raw zero values", r)
	}
}

func TestDecodePreservesGPSCoordinatesWithZeroAncillaryFields(t *testing.T) {
	b := syntheticRecord(1)
	clear(b[19:24])
	got, err := Decode(Frame{Codec: 8, Records: 1, Payload: b})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("records = %d, want 1", len(got))
	}
	r := got[0]
	if r.Longitude != -123456789 || r.Latitude != 456789012 || r.Altitude != 321 || r.Angle != 0 || r.Satellites != 0 || r.Speed != 0 {
		t.Fatalf("GPS fields = %+v", r)
	}
}

func TestDecodeAllowsZeroIOAndDuplicateIDs(t *testing.T) {
	b := syntheticRecord(5)
	payload := append(append([]byte(nil), b[:25]...), 2, 1, 7, 0xab, 1, 7, 0x12, 0x34, 0, 0)
	got, err := Decode(Frame{Codec: 8, Records: 1, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0].IO) != 2 || got[0].IO[0].ID != 7 || got[0].IO[1].ID != 7 {
		t.Fatalf("IO = %+v", got[0].IO)
	}
}

func TestDecodeRejectsOversizedPayload(t *testing.T) {
	payload := append(append([]byte(nil), syntheticRecord(1)[:25]...), 234, 234)
	payload = append(payload, make([]byte, 234*2)...)
	payload = append(payload, 0, 0, 0)
	if len(payload) != MaxWireFrame-14 {
		t.Fatalf("payload length = %d, want %d", len(payload), MaxWireFrame-14)
	}
	if _, err := Decode(Frame{Codec: 8, Records: 1, Payload: payload}); err == nil {
		t.Fatal("oversized payload accepted")
	}
}

func TestDecodeRejectsMalformedPayloads(t *testing.T) {
	valid := syntheticRecord(10)
	cases := map[string][]byte{
		"truncated": valid[:len(valid)-1],
		"trailing":  append(append([]byte(nil), valid...), 0),
		"timestamp overflow": func() []byte {
			b := append([]byte(nil), valid...)
			binary.BigEndian.PutUint64(b[:8], math.MaxUint64)
			return b
		}(),
		"IO count mismatch":    func() []byte { b := append([]byte(nil), valid...); b[25]++; return b }(),
		"group count overflow": func() []byte { b := append([]byte(nil), valid...); b[29] = 255; return b }(),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode(Frame{Codec: 8, Records: 1, Payload: payload}); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	if _, err := Decode(Frame{Codec: 8, Records: 2, Payload: valid}); err == nil {
		t.Fatal("record count mismatch accepted")
	}
	if _, err := Decode(Frame{Codec: 0x8e, Records: 1, Payload: valid}); err == nil {
		t.Fatal("unsupported codec accepted")
	}
}
