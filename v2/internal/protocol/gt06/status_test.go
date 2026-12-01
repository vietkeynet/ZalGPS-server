// SPDX-License-Identifier: Apache-2.0
package gt06

import (
	"encoding/binary"
	"testing"
)

func statusFrame(info byte) []byte {
	frame := []byte{0x78, 0x78, 0x0a, 0x13, info, 0x04, 0x03, 0x00, 0x01, 0x00, 0x11, 0, 0, 0x0d, 0x0a}
	binary.BigEndian.PutUint16(frame[11:13], crcITU(frame[2:11]))
	return frame
}

func TestDecodeStatusSyntheticExample(t *testing.T) {
	status, err := DecodeStatus(statusFrame(0x4b))
	if err != nil {
		t.Fatal(err)
	}
	if status.TerminalInfo != 0x4b || !status.GPSOn || status.ChargeOn || !status.ACCHigh || !status.Activated || status.AlarmCode != 1 {
		t.Fatalf("unexpected terminal info decode: %+v", status)
	}
	if status.VoltageLevel != 4 || status.SignalLevel != 3 || status.Alarm != 0 || status.Language != 1 || status.Serial != 0x0011 {
		t.Fatalf("unexpected remaining fields: %+v", status)
	}
}

func TestDecodeStatusIndividualBits(t *testing.T) {
	tests := []struct {
		name  string
		mask  byte
		check func(Status) bool
	}{
		{"oil disconnected", 0x80, func(s Status) bool { return s.OilDisconnected }},
		{"GPS", 0x40, func(s Status) bool { return s.GPSOn }},
		{"alarm bit 3", 0x08, func(s Status) bool { return s.AlarmCode == 1 }},
		{"alarm bit 4", 0x10, func(s Status) bool { return s.AlarmCode == 2 }},
		{"alarm bit 5", 0x20, func(s Status) bool { return s.AlarmCode == 4 }},
		{"charge", 0x04, func(s Status) bool { return s.ChargeOn }},
		{"ACC", 0x02, func(s Status) bool { return s.ACCHigh }},
		{"activated", 0x01, func(s Status) bool { return s.Activated }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status, err := DecodeStatus(statusFrame(test.mask))
			if err != nil {
				t.Fatal(err)
			}
			if !test.check(status) {
				t.Fatalf("mask %#02x decoded incorrectly: %+v", test.mask, status)
			}
		})
	}
}

func TestDecodeStatusRejectsInvalidFrames(t *testing.T) {
	tests := map[string]func([]byte){
		"crc":             func(frame []byte) { frame[4] ^= 1 },
		"wrong type 0x23": func(frame []byte) { frame[3] = 0x23; binary.BigEndian.PutUint16(frame[11:13], crcITU(frame[2:11])) },
		"length":          func(frame []byte) { frame[2] = 8 },
		"voltage":         func(frame []byte) { frame[5] = 7; binary.BigEndian.PutUint16(frame[11:13], crcITU(frame[2:11])) },
		"signal":          func(frame []byte) { frame[6] = 5; binary.BigEndian.PutUint16(frame[11:13], crcITU(frame[2:11])) },
		"alarm":           func(frame []byte) { frame[7] = 6; binary.BigEndian.PutUint16(frame[11:13], crcITU(frame[2:11])) },
		"language":        func(frame []byte) { frame[8] = 3; binary.BigEndian.PutUint16(frame[11:13], crcITU(frame[2:11])) },
		"terminal alarm":  func(frame []byte) { frame[4] = 0x28; binary.BigEndian.PutUint16(frame[11:13], crcITU(frame[2:11])) },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			frame := statusFrame(0)
			mutate(frame)
			if _, err := DecodeStatus(frame); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestDecodeStatusRejectsShortFrame(t *testing.T) {
	if _, err := DecodeStatus(statusFrame(0)[:14]); err == nil {
		t.Fatal("expected error")
	}
}
