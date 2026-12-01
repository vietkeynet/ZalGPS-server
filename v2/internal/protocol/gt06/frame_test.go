// SPDX-License-Identifier: Apache-2.0
package gt06

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

type gt06FragmentReader struct {
	r *bytes.Reader
	n int
}

func (r gt06FragmentReader) Read(p []byte) (int, error) {
	if len(p) > r.n {
		p = p[:r.n]
	}
	return r.r.Read(p)
}

func TestReadFrameFragmentedAndCoalesced(t *testing.T) {
	short := []byte{0x78, 0x78, 0x0d, 0x01, 0x01, 0x23, 0x45, 0x67, 0x89, 0x01, 0x23, 0x45, 0x00, 0x01, 0x8c, 0xdd, 0x0d, 0x0a}
	stream := append(append([]byte{}, short...), short...)
	r := gt06FragmentReader{r: bytes.NewReader(stream), n: 1}
	for range 2 {
		got, format, err := ReadFrame(r, MaxFrameBytes)
		if err != nil || format != Short || !bytes.Equal(got, short) {
			t.Fatalf("frame=%x format=%d err=%v", got, format, err)
		}
	}
	if r.r.Len() != 0 {
		t.Fatal("unconsumed stream bytes")
	}

}

func TestReadFrameConcoxLoginCRC(t *testing.T) {
	login := []byte{0x78, 0x78, 0x0d, 0x01, 0x01, 0x23, 0x45, 0x67, 0x89, 0x01, 0x23, 0x45, 0x00, 0x01, 0x8c, 0xdd, 0x0d, 0x0a}
	got, format, err := ReadFrame(bytes.NewReader(login), MaxFrameBytes)
	if err != nil || format != Short || !bytes.Equal(got, login) {
		t.Fatalf("frame=%x format=%d err=%v", got, format, err)
	}
	login[len(login)-4] ^= 1
	if _, _, err := ReadFrame(bytes.NewReader(login), MaxFrameBytes); !errors.Is(err, ErrFrame) {
		t.Fatalf("corrupt CRC accepted: %v", err)
	}
}

func TestReadFrameRejectsInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		name  string
		data  []byte
		limit int
		want  error
	}{
		{"short declared length below minimum", []byte{0x78, 0x78, 0x04}, MaxFrameBytes, ErrFrame},
		{"long declared length below minimum", []byte{0x79, 0x79, 0x00, 0x04}, MaxFrameBytes, ErrFrame},
		{"truncated body", []byte{0x78, 0x78, 0x0d, 1}, MaxFrameBytes, io.ErrUnexpectedEOF},
		{"oversized short", []byte{0x78, 0x78, 0xff}, 10, ErrFrameSize},
		{"unsupported long", []byte{0x79, 0x79, 0xff, 0xff}, MaxFrameBytes, ErrFrame},
		{"short end marker", []byte{0x78, 0x78, 0x0d, 1, 1, 0x23, 0x45, 0x67, 0x89, 1, 0x23, 0x45, 0, 1, 0x8c, 0xdd, 0, 0}, MaxFrameBytes, ErrFrame},
		{"long end marker", []byte{0x79, 0x79, 0, 5, 1, 2, 3, 4, 5, 0, 0}, MaxFrameBytes, ErrFrame},
		{"invalid limit", []byte{0x78, 0x78, 5}, 9, ErrFrameSize},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ReadFrame(bytes.NewReader(tc.data), tc.limit)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error=%v, want %v", err, tc.want)
			}
		})
	}
}

func FuzzReadFrame(f *testing.F) {
	f.Add([]byte{0x78, 0x78, 0x0d, 0x01, 0x01, 0x23, 0x45, 0x67, 0x89, 0x01, 0x23, 0x45, 0x00, 0x01, 0x8c, 0xdd, 0x0d, 0x0a}, MaxFrameBytes)
	f.Add([]byte{0x79, 0x79, 0, 5, 1, 2, 3, 4, 5, 0x0d, 0x0a}, MaxFrameBytes)
	f.Add([]byte{0x78, 0x78, 0xff}, 8)
	f.Fuzz(func(t *testing.T, data []byte, limit int) {
		if len(data) > MaxFrameBytes*2 {
			return
		}
		frame, format, err := ReadFrame(bytes.NewReader(data), limit)
		if err != nil {
			return
		}
		if len(frame) > limit || len(frame) > MaxFrameBytes || len(frame) < 10 {
			t.Fatalf("accepted invalid frame length %d for limit %d", len(frame), limit)
		}
		length := int(frame[2])
		if format != Short || crcITU(frame[2:len(frame)-4]) != uint16(frame[len(frame)-4])<<8|uint16(frame[len(frame)-3]) {
			t.Fatal("accepted unsupported or bad CRC frame")
		}
		if len(frame) != 2+int(format)+length+2 {
			t.Fatalf("frame length field %d disagrees with total %d", length, len(frame))
		}
	})
}

func TestCRC16X25KnownVector(t *testing.T) {
	if got := crcITU([]byte("123456789")); got != 0x906e {
		t.Fatalf("CRC=%04x want=906e", got)
	}
}
func TestUnverifiedLongFrameFailsClosed(t *testing.T) {
	r := bytes.NewReader([]byte{0x79, 0x79, 0, 5, 1, 2, 3, 4, 5, 0x0d, 0x0a})
	b, format, err := ReadFrame(r, MaxFrameBytes)
	if b != nil || format != 0 || !errors.Is(err, ErrFrame) || r.Len() != 9 {
		t.Fatalf("long accepted or consumed body: format=%d err=%v remaining=%d", format, err, r.Len())
	}
}
