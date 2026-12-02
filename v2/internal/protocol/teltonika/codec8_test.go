package teltonika

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

func makeFrame(data []byte) []byte {
	out := make([]byte, 8+len(data)+4)
	binary.BigEndian.PutUint32(out[4:8], uint32(len(data)))
	copy(out[8:], data)
	binary.BigEndian.PutUint16(out[len(out)-2:], crc16(data))
	return out
}

func validData(payloadLen int) []byte {
	data := make([]byte, payloadLen+3)
	data[0], data[1], data[len(data)-1] = 0x08, 1, 1
	return data
}

func TestReadFrame(t *testing.T) {
	t.Run("split and coalesced", func(t *testing.T) {
		wire := append(makeFrame(validData(2)), makeFrame(validData(1))...)
		r := &chunkReader{data: wire}
		first, err := ReadFrame(r, MaxWireFrame)
		if err != nil || first.Codec != 8 || first.Records != 1 || !bytes.Equal(first.Payload, []byte{0, 0}) {
			t.Fatalf("first frame = %#v, %v", first, err)
		}
		second, err := ReadFrame(r, MaxWireFrame)
		if err != nil || second.Codec != 8 {
			t.Fatalf("second frame = %#v, %v", second, err)
		}
	})

	t.Run("official example CRC cross-check", func(t *testing.T) {
		wire, err := bytesFromHex("000000000000003608010000016B40D8EA30010000000000000000000000000000000105021503010101425E0F01F10000601A014E0000000000000000010000C7CF")
		if err != nil {
			t.Fatal(err)
		}
		frame, err := ReadFrame(bytes.NewReader(wire), MaxWireFrame)
		if err != nil || frame.Codec != 8 || frame.Records != 1 {
			t.Fatalf("frame = %#v, %v", frame, err)
		}
		if crc16(wire[8:62]) != 0xc7cf {
			t.Fatalf("example CRC = %04X", crc16(wire[8:62]))
		}
	})

	t.Run("512-byte boundary and downward cap", func(t *testing.T) {
		wire := makeFrame(validData(512 - 15))
		if len(wire) != 512 {
			t.Fatalf("wire size = %d", len(wire))
		}
		if _, err := ReadFrame(bytes.NewReader(wire), MaxWireFrame+1); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFrame(bytes.NewReader(wire), 511); !errors.Is(err, ErrFrame) {
			t.Fatalf("lower limit error = %v", err)
		}
		r := &countReader{data: makeFrame(validData(0))}
		if _, err := ReadFrame(r, 14); !errors.Is(err, ErrLimit) {
			t.Fatalf("too-low limit error = %v", err)
		}
		if r.read != 0 {
			t.Fatalf("read %d bytes for undersized limit", r.read)
		}
	})

	t.Run("huge length rejected before body read", func(t *testing.T) {
		header := []byte{0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}
		r := &countReader{data: header}
		if _, err := ReadFrame(r, MaxWireFrame); !errors.Is(err, ErrFrame) {
			t.Fatalf("error = %v", err)
		}
		if r.read != len(header) {
			t.Fatalf("read %d bytes", r.read)
		}
	})

	for name, wire := range map[string][]byte{
		"preamble":      func() []byte { b := makeFrame(validData(0)); b[0] = 1; return b }(),
		"codec":         func() []byte { d := validData(0); d[0] = 9; return makeFrame(d) }(),
		"zero count":    func() []byte { d := validData(0); d[1], d[len(d)-1] = 0, 0; return makeFrame(d) }(),
		"unequal count": func() []byte { d := validData(0); d[len(d)-1] = 2; return makeFrame(d) }(),
		"CRC upper bits": func() []byte {
			b := makeFrame(validData(0))
			b[len(b)-4] = 1
			return b
		}(),
		"CRC mismatch": func() []byte { b := makeFrame(validData(0)); b[len(b)-1] ^= 1; return b }(),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadFrame(bytes.NewReader(wire), MaxWireFrame); !errors.Is(err, ErrFrame) {
				t.Fatalf("error = %v", err)
			}
		})
	}

	for name, wire := range map[string][]byte{
		"preamble": {0, 0},
		"length":   {0, 0, 0, 0, 0, 0, 0},
		"data":     {0, 0, 0, 0, 0, 0, 0, 3, 8},
		"trailer":  makeFrame(validData(0))[:14],
	} {
		t.Run("truncated "+name, func(t *testing.T) {
			if _, err := ReadFrame(bytes.NewReader(wire), MaxWireFrame); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("error = %v", err)
			}
		})
	}
	if _, err := ReadFrame(bytes.NewReader(nil), 0); !errors.Is(err, ErrLimit) {
		t.Fatalf("zero limit error = %v", err)
	}
}

func FuzzReadFrame(f *testing.F) {
	f.Add(makeFrame(validData(1)))
	f.Add([]byte{0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, wire []byte) {
		if len(wire) > MaxWireFrame*2 {
			return
		}
		_, _ = ReadFrame(bytes.NewReader(wire), MaxWireFrame)
	})
}

type chunkReader struct{ data []byte }

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := 1
	if n > len(p) {
		n = len(p)
	}
	p[0] = r.data[0]
	r.data = r.data[1:]
	return n, nil
}

type countReader struct {
	data []byte
	read int
}

func (r *countReader) Read(p []byte) (int, error) {
	n := copy(p, r.data[r.read:])
	r.read += n
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

func bytesFromHex(s string) ([]byte, error) { return hex.DecodeString(s) }
