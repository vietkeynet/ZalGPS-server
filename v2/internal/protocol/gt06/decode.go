// SPDX-License-Identifier: Apache-2.0
// Package gt06 contains parser-only GT06 framing primitives.
package gt06

import (
	"encoding/binary"
	"fmt"
)

// Login contains the fixed-width terminal identifier and packet serial.
// TerminalID is untrusted identity data; it is not an authentication credential.
type Login struct {
	TerminalID [8]byte
	Serial     uint16
}

// DecodeLogin decodes only the standard short 0x01 login frame.
func DecodeLogin(frame []byte) (Login, error) {
	var login Login
	if len(frame) != 18 || frame[0] != 0x78 || frame[1] != 0x78 || frame[2] != 0x0d || frame[3] != 0x01 || frame[16] != 0x0d || frame[17] != 0x0a {
		return login, fmt.Errorf("%w: invalid login frame shape", ErrFrame)
	}
	if crcITU(frame[2:14]) != binary.BigEndian.Uint16(frame[14:16]) {
		return login, fmt.Errorf("%w: CRC mismatch", ErrFrame)
	}
	for _, b := range frame[4:12] {
		if b>>4 > 9 || b&0x0f > 9 {
			return login, fmt.Errorf("%w: invalid terminal ID BCD", ErrFrame)
		}
	}
	copy(login.TerminalID[:], frame[4:12])
	login.Serial = binary.BigEndian.Uint16(frame[12:14])
	return login, nil
}

// Timestamp stores UTC calendar components in wire order [year, month, day, hour, minute, second]; year is offset from 2000.
type Position struct {
	Timestamp    [6]byte
	LatitudeRaw  uint32
	LongitudeRaw uint32
	Speed        byte
	CourseStatus uint16
	Satellites   uint8
	HasFix       bool
	North        bool
	East         bool
	MCC          uint16
	MNC          byte
	LAC          uint16
	CellID       uint32
	Serial       uint16
}

// DecodePosition decodes only the standard short 0x12 GPS frame.
func DecodePosition(frame []byte) (Position, error) {
	var position Position
	if len(frame) != 36 || frame[0] != 0x78 || frame[1] != 0x78 || frame[2] != 0x1f || frame[3] != 0x12 || frame[34] != 0x0d || frame[35] != 0x0a {
		return position, fmt.Errorf("%w: invalid position frame shape", ErrFrame)
	}
	if crcITU(frame[2:32]) != binary.BigEndian.Uint16(frame[32:34]) {
		return position, fmt.Errorf("%w: CRC mismatch", ErrFrame)
	}
	info := frame[10]
	if info>>4 != 0x0c {
		return position, fmt.Errorf("%w: unsupported GPS info length", ErrFrame)
	}
	lat := binary.BigEndian.Uint32(frame[11:15])
	lon := binary.BigEndian.Uint32(frame[15:19])
	course := binary.BigEndian.Uint16(frame[20:22])
	if lat > 162000000 || lon > 324000000 || course&0xc000 != 0 || course&0x03ff > 360 {
		return position, fmt.Errorf("%w: position field out of range", ErrFrame)
	}
	copy(position.Timestamp[:], frame[4:10])
	ts := position.Timestamp
	// GT06 year byte represents 2000..2099; validate calendar dates against Gregorian leap years.
	if ts[0] > 99 || ts[1] < 1 || ts[1] > 12 || ts[2] < 1 || ts[3] > 23 || ts[4] > 59 || ts[5] > 59 {
		return Position{}, fmt.Errorf("%w: timestamp component out of range", ErrFrame)
	}
	year := int(ts[0]) + 2000
	monthDays := [...]byte{31, 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	if ts[1] == 2 && (year%400 == 0 || year%4 == 0 && year%100 != 0) {
		monthDays[1] = 29
	}
	if ts[2] > monthDays[ts[1]-1] {
		return Position{}, fmt.Errorf("%w: timestamp day out of range", ErrFrame)
	}
	position.LatitudeRaw, position.LongitudeRaw = lat, lon
	position.Speed, position.CourseStatus = frame[19], course
	position.Satellites = info & 0x0f
	position.HasFix = course&0x1000 != 0
	position.North, position.East = course&0x0400 != 0, course&0x0800 == 0
	position.MCC = binary.BigEndian.Uint16(frame[22:24])
	position.MNC = frame[24]
	position.LAC = binary.BigEndian.Uint16(frame[25:27])
	position.CellID = uint32(frame[27])<<16 | uint32(frame[28])<<8 | uint32(frame[29])
	position.Serial = binary.BigEndian.Uint16(frame[30:32])
	return position, nil
}
