// SPDX-License-Identifier: Apache-2.0
package gt06

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"time"
)

func TestCodecReadMapsPosition(t *testing.T) {
	frame := positionFixture()
	position, err := (Codec{}).Read(bytes.NewReader(frame))
	if err != nil {
		t.Fatal(err)
	}
	if !position.FixTime.Equal(time.Date(2024, 2, 29, 23, 59, 58, 0, time.UTC)) {
		t.Fatalf("FixTime = %v", position.FixTime)
	}
	if position.Latitude == nil || math.Abs(*position.Latitude-55.55555555555556) > 1e-12 || position.Longitude == nil || math.Abs(*position.Longitude-106.66666666666667) > 1e-12 {
		t.Fatalf("coordinates = %v, %v", position.Latitude, position.Longitude)
	}
	if position.SpeedKPH == nil || *position.SpeedKPH != 42 {
		t.Fatalf("SpeedKPH = %v", position.SpeedKPH)
	}
}

func TestCodecReadAppliesDirectionsAndYearPivot(t *testing.T) {
	frame := positionFixture()
	frame[4] = 99
	frame[6] = 28
	binaryCourse := uint16(0x1474) &^ 0x0c00 // Clear north and east direction bits: south and west.
	frame[20], frame[21] = byte(binaryCourse>>8), byte(binaryCourse)
	binary.BigEndian.PutUint16(frame[32:34], crcITU(frame[2:32]))
	position, err := (Codec{}).Read(bytes.NewReader(frame))
	if err != nil {
		t.Fatal(err)
	}
	if position.Latitude == nil || math.Abs(*position.Latitude+55.55555555555556) > 1e-12 || position.Longitude == nil || math.Abs(*position.Longitude+106.66666666666667) > 1e-12 {
		t.Fatalf("signed coordinates = %v, %v", position.Latitude, position.Longitude)
	}
	if position.FixTime.Year() != 2099 {
		t.Fatalf("year = %d, want 2099", position.FixTime.Year())
	}
}

func TestCodecReadRejectsNoFixAndInvalidFrame(t *testing.T) {
	frame := positionFixture()
	course := binary.BigEndian.Uint16(frame[20:22]) &^ 0x1000
	binary.BigEndian.PutUint16(frame[20:22], course)
	binary.BigEndian.PutUint16(frame[32:34], crcITU(frame[2:32]))
	if _, err := (Codec{}).Read(bytes.NewReader(frame)); !errors.Is(err, ErrNoFix) {
		t.Fatalf("no-fix error = %v", err)
	}
	if _, err := (Codec{}).Read(bytes.NewReader(frame[:10])); err == nil {
		t.Fatal("expected truncated frame error")
	}
}

func TestCodecReadZeroCoordinatesArePositiveZero(t *testing.T) {
	frame := positionFixture()
	binary.BigEndian.PutUint32(frame[11:15], 0)
	binary.BigEndian.PutUint32(frame[15:19], 0)
	binary.BigEndian.PutUint16(frame[32:34], crcITU(frame[2:32]))
	position, err := (Codec{}).Read(bytes.NewReader(frame))
	if err != nil {
		t.Fatal(err)
	}
	if position.Latitude == nil || math.Signbit(*position.Latitude) || position.Longitude == nil || math.Signbit(*position.Longitude) {
		t.Fatalf("zero coordinates = %v, %v", position.Latitude, position.Longitude)
	}
}
