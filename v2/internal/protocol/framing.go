// SPDX-License-Identifier: Apache-2.0
// Package protocol provides bounded primitives for protocol codecs. It opens no listeners.
package protocol

import (
	"errors"
	"io"
)

// MaxFrameBytes caps a single allocation; individual profiles must use smaller limits as needed.
const MaxFrameBytes = 64 * 1024

var ErrFrameSize = errors.New("invalid protocol frame size")

// ReadFrameBody reads exactly the body length after the codec validates the
// header and bounded declared length. Checksum validation follows body reading
// but must precede decoding or ingest. A transport must impose read deadlines
// and a connection limit before calling this helper.
// No bytes are read for invalid sizes; a partial body is never returned as valid.
func ReadFrameBody(r io.Reader, length, limit int) ([]byte, error) {
	if limit < 1 || limit > MaxFrameBytes || length < 1 || length > limit {
		return nil, ErrFrameSize
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return body, nil
}
