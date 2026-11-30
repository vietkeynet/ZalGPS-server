// SPDX-License-Identifier: Apache-2.0
package protocol

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestReadFrameBodyBounds(t *testing.T) {
	for _, pair := range [][2]int{{0, 8}, {-1, 8}, {9, 8}, {1, 0}, {1, MaxFrameBytes + 1}, {MaxFrameBytes + 1, MaxFrameBytes}} {
		r := bytes.NewReader([]byte("abcdef"))
		b, err := ReadFrameBody(r, pair[0], pair[1])
		if !errors.Is(err, ErrFrameSize) || b != nil || r.Len() != 6 {
			t.Fatalf("size %v: body=%v err=%v remaining=%d", pair, b, err, r.Len())
		}
	}
}

func TestReadFrameBodyConcatenatedAndTruncated(t *testing.T) {
	r := bytes.NewReader([]byte("abcdefg"))
	for _, want := range []string{"abc", "def"} {
		b, err := ReadFrameBody(r, 3, 3)
		if err != nil || string(b) != want {
			t.Fatalf("body=%q err=%v", b, err)
		}
	}
	b, err := ReadFrameBody(r, 3, 3)
	if b != nil || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated: body=%v err=%v", b, err)
	}
}

func FuzzReadFrameBody(f *testing.F) {
	f.Add([]byte("abc"), 3, 8)
	f.Add([]byte("abc"), 4, 8)
	f.Add([]byte("abc"), -1, 8)
	f.Fuzz(func(t *testing.T, data []byte, length, limit int) {
		r := bytes.NewReader(data)
		b, err := ReadFrameBody(r, length, limit)
		if limit < 1 || limit > MaxFrameBytes || length < 1 || length > limit {
			if !errors.Is(err, ErrFrameSize) || b != nil || r.Len() != len(data) {
				t.Fatal("invalid size consumed data or returned a frame")
			}
			return
		}
		if length > len(data) {
			if err == nil || b != nil {
				t.Fatal("truncated frame accepted")
			}
			return
		}
		if err != nil || !bytes.Equal(b, data[:length]) || r.Len() != len(data)-length {
			t.Fatal("frame boundary mismatch")
		}
	})
}
