package teltonika

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const MaxWireFrame = 512

var (
	ErrFrame = errors.New("invalid Codec 8 TCP frame")
	ErrLimit = errors.New("invalid frame limit")
)

// Frame holds framing fields and opaque AVL record bytes.
type Frame struct {
	Codec   byte
	Records byte
	Payload []byte
}

// ReadFrame reads exactly one frame, leaving subsequent bytes unread.
func ReadFrame(r io.Reader, limit int) (Frame, error) {
	var frame Frame
	if limit < 15 {
		return frame, ErrLimit
	}
	if limit > MaxWireFrame {
		limit = MaxWireFrame
	}

	var header [8]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return frame, err
	}
	if header[0] != 0 || header[1] != 0 || header[2] != 0 || header[3] != 0 {
		return frame, fmt.Errorf("%w: nonzero preamble", ErrFrame)
	}
	length := binary.BigEndian.Uint32(header[4:])
	if length < 3 || uint64(length)+12 > uint64(limit) {
		return frame, fmt.Errorf("%w: invalid data length %d", ErrFrame, length)
	}

	data := make([]byte, int(length))
	if _, err := io.ReadFull(r, data); err != nil {
		return frame, err
	}
	var trailer [4]byte
	if _, err := io.ReadFull(r, trailer[:]); err != nil {
		return frame, err
	}
	if data[0] != 0x08 {
		return frame, fmt.Errorf("%w: codec %#02x", ErrFrame, data[0])
	}
	if data[1] == 0 || data[1] != data[len(data)-1] {
		return frame, fmt.Errorf("%w: record counts differ or are zero", ErrFrame)
	}
	if binary.BigEndian.Uint32(trailer[:4])>>16 != 0 {
		return frame, fmt.Errorf("%w: CRC upper bits nonzero", ErrFrame)
	}
	if crc16(data) != uint16(binary.BigEndian.Uint32(trailer[:4])) {
		return frame, fmt.Errorf("%w: CRC mismatch", ErrFrame)
	}
	frame = Frame{Codec: data[0], Records: data[1], Payload: data[2 : len(data)-1]}
	return frame, nil
}

func crc16(data []byte) uint16 {
	crc := uint16(0)
	for _, b := range data {
		crc ^= uint16(b)
		for range 8 {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0xa001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}
