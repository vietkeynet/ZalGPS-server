package teltonika

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"
)

var ErrPayload = errors.New("invalid Codec 8 AVL payload")

type IOValue struct {
	ID    byte
	Width byte
	Value uint64
}

type Record struct {
	Timestamp  time.Time
	Priority   byte
	Longitude  int32
	Latitude   int32
	Altitude   uint16
	Angle      uint16
	Satellites byte
	Speed      uint16
	IOEventID  byte
	IO         []IOValue
}

// Decode parses Codec 8 records while preserving GPS fields without assigning fix-validity semantics.
func Decode(frame Frame) ([]Record, error) {
	if frame.Codec != 0x08 || frame.Records == 0 {
		return nil, fmt.Errorf("%w: codec or record count", ErrPayload)
	}
	if len(frame.Payload) > MaxWireFrame-15 {
		return nil, fmt.Errorf("%w: payload exceeds frame limit", ErrPayload)
	}
	p := parser{data: frame.Payload}
	records := make([]Record, 0, int(frame.Records))
	for range int(frame.Records) {
		r, err := p.record()
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	if p.remaining() != 0 {
		return nil, fmt.Errorf("%w: trailing bytes", ErrPayload)
	}
	return records, nil
}

type parser struct {
	data []byte
	off  int
}

func (p *parser) take(n int) ([]byte, error) {
	if n < 0 || n > p.remaining() {
		return nil, fmt.Errorf("%w: truncated field", ErrPayload)
	}
	b := p.data[p.off : p.off+n]
	p.off += n
	return b, nil
}

func (p *parser) remaining() int { return len(p.data) - p.off }

func (p *parser) byte() (byte, error) {
	b, err := p.take(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (p *parser) record() (Record, error) {
	var r Record
	b, err := p.take(8)
	if err != nil {
		return r, err
	}
	ms := binary.BigEndian.Uint64(b)
	if ms > math.MaxInt64 {
		return r, fmt.Errorf("%w: timestamp out of range", ErrPayload)
	}
	r.Timestamp = time.UnixMilli(int64(ms)).UTC()
	if r.Priority, err = p.byte(); err != nil {
		return r, err
	}
	b, err = p.take(15)
	if err != nil {
		return r, err
	}
	r.Longitude = int32(binary.BigEndian.Uint32(b[0:4]))
	r.Latitude = int32(binary.BigEndian.Uint32(b[4:8]))
	r.Altitude = binary.BigEndian.Uint16(b[8:10])
	r.Angle = binary.BigEndian.Uint16(b[10:12])
	r.Satellites = b[12]
	r.Speed = binary.BigEndian.Uint16(b[13:15])
	if r.IOEventID, err = p.byte(); err != nil {
		return r, err
	}
	var total byte
	var observed int
	if total, err = p.byte(); err != nil {
		return r, err
	}
	count, err := p.byte()
	if err != nil {
		return r, err
	}
	r.IO, err = p.ioGroup(&observed, count, 1)
	if err != nil {
		return r, err
	}
	for _, width := range []byte{2, 4, 8} {
		count, e := p.byte()
		if e != nil {
			return r, e
		}
		values, e := p.ioGroup(&observed, count, width)
		if e != nil {
			return r, e
		}
		r.IO = append(r.IO, values...)
	}
	if observed != int(total) {
		return r, fmt.Errorf("%w: IO count mismatch", ErrPayload)
	}
	return r, nil
}

func (p *parser) ioGroup(observed *int, count, width byte) ([]IOValue, error) {
	values := make([]IOValue, 0, int(count))
	*observed += int(count)
	for range int(count) {
		id, err := p.byte()
		if err != nil {
			return nil, err
		}
		b, err := p.take(int(width))
		if err != nil {
			return nil, err
		}
		var value uint64
		switch width {
		case 1:
			value = uint64(b[0])
		case 2:
			value = uint64(binary.BigEndian.Uint16(b))
		case 4:
			value = uint64(binary.BigEndian.Uint32(b))
		case 8:
			value = binary.BigEndian.Uint64(b)
		default:
			return nil, fmt.Errorf("%w: unsupported IO width", ErrPayload)
		}
		values = append(values, IOValue{ID: id, Width: width, Value: value})
	}
	return values, nil
}
