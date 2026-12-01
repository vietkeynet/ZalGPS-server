// SPDX-License-Identifier: Apache-2.0
// Package gt06 contains parser-only GT06 framing primitives.
package gt06

import (
	"encoding/binary"
	"fmt"
)

// Status contains only terminal status fields from a short 0x13 frame.
type Status struct {
	TerminalInfo    byte
	OilDisconnected bool
	GPSOn           bool
	AlarmCode       uint8
	ChargeOn        bool
	ACCHigh         bool
	Activated       bool
	VoltageLevel    uint8
	SignalLevel     uint8
	Alarm           uint8
	Language        uint8
	Serial          uint16
}

// DecodeStatus decodes a short GT06 status frame returned by ReadFrame.
func DecodeStatus(frame []byte) (Status, error) {
	var status Status
	if len(frame) != 15 || frame[0] != 0x78 || frame[1] != 0x78 || frame[2] != 0x0a || frame[3] != 0x13 || frame[13] != 0x0d || frame[14] != 0x0a {
		return status, fmt.Errorf("%w: invalid status frame shape", ErrFrame)
	}
	if crcITU(frame[2:11]) != binary.BigEndian.Uint16(frame[11:13]) {
		return status, fmt.Errorf("%w: CRC mismatch", ErrFrame)
	}
	info, voltage, signal := frame[4], frame[5], frame[6]
	alarm, language := frame[7], frame[8]
	if voltage > 6 || signal > 4 || alarm > 5 || (language != 1 && language != 2) || (info>>3)&7 > 4 {
		return status, fmt.Errorf("%w: status field out of range", ErrFrame)
	}
	status = Status{
		TerminalInfo: info, OilDisconnected: info&0x80 != 0, GPSOn: info&0x40 != 0,
		AlarmCode: (info >> 3) & 7, ChargeOn: info&4 != 0, ACCHigh: info&2 != 0,
		Activated: info&1 != 0, VoltageLevel: voltage, SignalLevel: signal,
		Alarm: alarm, Language: language, Serial: binary.BigEndian.Uint16(frame[9:11]),
	}
	return status, nil
}
