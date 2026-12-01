// SPDX-License-Identifier: Apache-2.0
// Package gt06 contains parser-only GT06 framing primitives.
package gt06

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// A short frame has at most 255 bytes of declared length plus 5 framing bytes.
const MaxFrameBytes = 260

var (
	ErrFrame     = errors.New("invalid GT06 frame")
	ErrFrameSize = errors.New("GT06 frame exceeds size limit")
)

type Format uint8

const (
	Short Format = iota + 1
	Long         // Reserved; long-frame CRC/variant contract is not accepted yet.
)

// ReadFrame reads one CRC-validated short 0x7878 frame, including its 0D0A end marker.
// Unsupported long 0x7979 frames fail closed before body allocation.
// The length field counts message type through CRC; it excludes header, length, and tail.
// limit must allow the minimum ten-byte short frame.
func ReadFrame(r io.Reader, limit int) ([]byte, Format, error) {
	if limit < 10 || limit > MaxFrameBytes {
		return nil, 0, ErrFrameSize
	}
	var header [3]byte
	if _, err := io.ReadFull(r, header[:2]); err != nil {
		return nil, 0, err
	}
	if binary.BigEndian.Uint16(header[:2]) != 0x7878 {
		return nil, 0, fmt.Errorf("%w: unsupported header", ErrFrame)
	}
	if _, err := io.ReadFull(r, header[2:]); err != nil {
		return nil, 0, err
	}
	length := int(header[2])
	const headerLength = 3
	total := headerLength + length + 2
	if length < 5 {
		return nil, 0, ErrFrame
	}
	if total > limit {
		return nil, 0, ErrFrameSize
	}
	frame := make([]byte, total)
	copy(frame, header[:headerLength])
	if _, err := io.ReadFull(r, frame[headerLength:]); err != nil {
		return nil, 0, err
	}
	if frame[total-2] != 0x0d || frame[total-1] != 0x0a {
		return nil, 0, fmt.Errorf("%w: missing end marker", ErrFrame)
	}
	if crcITU(frame[2:total-4]) != binary.BigEndian.Uint16(frame[total-4:total-2]) {
		return nil, 0, fmt.Errorf("%w: CRC mismatch", ErrFrame)
	}
	return frame, Short, nil
}

// crcITU computes reflected CRC-ITU with 0xffff initialization and final complement.
func crcITU(data []byte) uint16 {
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
