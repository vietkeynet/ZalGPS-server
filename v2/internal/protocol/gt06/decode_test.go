// SPDX-License-Identifier: Apache-2.0
package gt06

import (
	"encoding/binary"
	"testing"
)

func loginFixture() []byte {
	f := []byte{0x78, 0x78, 0x0d, 0x01, 0x01, 0x23, 0x45, 0x67, 0x89, 0x01, 0x23, 0x45, 0x12, 0x34, 0, 0, 0x0d, 0x0a}
	binary.BigEndian.PutUint16(f[14:16], crcITU(f[2:14]))
	return f
}

func positionFixture() []byte {
	f := []byte{0x78, 0x78, 0x1f, 0x12, 24, 0x02, 0x1d, 0x17, 0x3b, 0x3a, 0xc5, 0x05, 0xf5, 0xe1, 0x00, 0x0b, 0x71, 0xb0, 0x00, 0x2a, 0x14, 0x74, 0x01, 0x34, 0x02, 0x12, 0x34, 0x01, 0x02, 0x03, 0xab, 0xcd, 0, 0, 0x0d, 0x0a}
	binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32]))
	return f
}

func TestDecodeLoginFields(t *testing.T) {
	got, err := DecodeLogin(loginFixture())
	if err != nil {
		t.Fatal(err)
	}
	if got.TerminalID != [8]byte{1, 0x23, 0x45, 0x67, 0x89, 1, 0x23, 0x45} || got.Serial != 0x1234 {
		t.Fatalf("unexpected login: %+v", got)
	}
}

func TestDecodeLoginRejectsMalformedFrames(t *testing.T) {
	for name, mutate := range map[string]func([]byte){
		"crc":    func(f []byte) { f[4] ^= 1 },
		"type":   func(f []byte) { f[3] = 2; binary.BigEndian.PutUint16(f[14:16], crcITU(f[2:14])) },
		"length": func(f []byte) { f[2] = 0x0e },
		"BCD":    func(f []byte) { f[4] = 0xfa; binary.BigEndian.PutUint16(f[14:16], crcITU(f[2:14])) },
	} {
		t.Run(name, func(t *testing.T) {
			f := loginFixture()
			mutate(f)
			if _, err := DecodeLogin(f); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	if _, err := DecodeLogin(loginFixture()[:17]); err == nil {
		t.Fatal("expected truncated frame error")
	}
}

func TestDecodePositionFields(t *testing.T) {
	got, err := DecodePosition(positionFixture())
	if err != nil {
		t.Fatal(err)
	}
	if got.Timestamp != [6]byte{24, 2, 0x1d, 0x17, 0x3b, 0x3a} || got.LatitudeRaw != 100000000 || got.LongitudeRaw != 192000000 || got.Speed != 42 || got.CourseStatus != 0x1474 || got.Satellites != 5 || !got.HasFix || !got.North || !got.East || got.MCC != 0x0134 || got.MNC != 2 || got.LAC != 0x1234 || got.CellID != 0x010203 || got.Serial != 0xabcd {
		t.Fatalf("unexpected position: %+v", got)
	}
}
func TestDecodePositionConcoxStatusExample(t *testing.T) {
	f := positionFixture()
	binary.BigEndian.PutUint16(f[20:22], 0x154c)
	binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32]))
	got, err := DecodePosition(f)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasFix || !got.East || !got.North || got.CourseStatus != 0x154c || got.CourseStatus&0x03ff != 332 {
		t.Fatalf("unexpected documented course-status decode: %+v", got)
	}
}
func TestDecodePositionPreservesDifferentialStatus(t *testing.T) {
	f := positionFixture()
	binary.BigEndian.PutUint16(f[20:22], 0x3474)
	binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32]))
	got, err := DecodePosition(f)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasFix || !got.North || !got.East || got.CourseStatus != 0x3474 {
		t.Fatalf("differential-status bit not preserved: %+v", got)
	}

}
func TestDecodePositionNoFixAndBounds(t *testing.T) {
	f := positionFixture()
	f[20], f[21] = 0x04, 0x74 // no fix, north, east; course 116.
	binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32]))
	got, err := DecodePosition(f)
	if err != nil {
		t.Fatal(err)
	}
	if got.HasFix || !got.North || !got.East || got.LatitudeRaw != 100000000 || got.LongitudeRaw != 192000000 || got.CourseStatus != 0x0474 {
		t.Fatalf("unexpected no-fix result: %+v", got)
	}
	for name, status := range map[string]struct {
		bits        uint16
		north, east bool
	}{
		"east north fix": {0x1400, true, true},
		"west north fix": {0x1c00, true, false},
		"east south fix": {0x1000, false, true},
		"west south fix": {0x1800, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := positionFixture()
			binary.BigEndian.PutUint16(f[20:22], status.bits|0x74)
			binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32]))
			got, err := DecodePosition(f)
			if err != nil {
				t.Fatal(err)
			}
			if !got.HasFix || got.North != status.north || got.East != status.east {
				t.Fatalf("unexpected flags: %+v", got)
			}
		})
	}
	for _, reserved := range []uint16{0x4000, 0x8000} {
		f := positionFixture()
		binary.BigEndian.PutUint16(f[20:22], 0x1474|reserved)
		binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32]))
		if _, err := DecodePosition(f); err == nil {
			t.Fatalf("reserved status bits %#04x accepted", reserved)
		}
	}
	dates := []struct {
		date  [3]byte
		valid bool
	}{
		{[3]byte{24, 2, 29}, true},
		{[3]byte{0, 2, 29}, true},
		{[3]byte{0, 3, 1}, true},
		{[3]byte{24, 2, 30}, false},
		{[3]byte{24, 4, 31}, false},
		{[3]byte{25, 2, 29}, false},
		{[3]byte{99, 2, 29}, false},
		{[3]byte{100, 1, 1}, false},
	}
	for _, tc := range dates {
		f := positionFixture()
		f[4], f[5], f[6] = tc.date[0], tc.date[1], tc.date[2]
		binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32]))
		_, err := DecodePosition(f)
		if tc.valid && err != nil {
			t.Fatalf("valid date rejected: %v: %v", tc.date, err)
		} else if !tc.valid && err == nil {
			t.Fatalf("impossible date accepted: %v", tc.date)
		}
	}
	for name, mutate := range map[string]func([]byte){
		"crc":             func(f []byte) { f[11] ^= 1 },
		"type":            func(f []byte) { f[3] = 0x13; binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32])) },
		"length":          func(f []byte) { f[2] = 0x20 },
		"GPS info length": func(f []byte) { f[10] = 0xb5; binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32])) },
		"latitude": func(f []byte) {
			binary.BigEndian.PutUint32(f[11:15], 162000001)
			binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32]))
		},
		"longitude": func(f []byte) {
			binary.BigEndian.PutUint32(f[15:19], 324000001)
			binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32]))
		},
		"course": func(f []byte) {
			binary.BigEndian.PutUint16(f[20:22], 0x0169)
			binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32]))
		},
		"date": func(f []byte) { f[5] = 13; binary.BigEndian.PutUint16(f[32:34], crcITU(f[2:32])) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := positionFixture()
			mutate(bad)
			if _, err := DecodePosition(bad); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	if _, err := DecodePosition(positionFixture()[:35]); err == nil {
		t.Fatal("expected truncated frame error")
	}
}
