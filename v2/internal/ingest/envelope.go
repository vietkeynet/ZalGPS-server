// SPDX-License-Identifier: Apache-2.0
package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"time"
)

// Version 1: fixTime (UTC), deviceTime (UTC, optional), lat/lon (WGS84 degrees),
// speedKph (km/h, optional), quality (optional bounded), sensors (optional bounded map).
// Tenant/device are not envelope fields; any context identity is caller-supplied and unverified by this adapter.
type TelemetryEnvelope struct {
	Version    int        `json:"version"`
	FixTime    time.Time  `json:"fixTime"`
	DeviceTime *time.Time `json:"deviceTime,omitempty"`
	Latitude   float64    `json:"latitude"`
	Longitude  float64    `json:"longitude"`
	SpeedKPH   *float64   `json:"speedKph,omitempty"`
	Quality    *Quality   `json:"quality,omitempty"`
	Sensors    *Sensors   `json:"sensors,omitempty"`
}

const (
	// CurrentEnvelopeVersion is the only supported version.
	CurrentEnvelopeVersion = 1
	// MaxEnvelopeSize is the maximum JSON payload size for an envelope.
	MaxEnvelopeSize = 4096
)

// Quality represents bounded position quality metrics.
type Quality struct {
	HDOP     *float64 `json:"hdop,omitempty"`     // horizontal dilution of precision, 0.5-99.9
	VDOP     *float64 `json:"vdop,omitempty"`     // vertical dilution of precision, 0.5-99.9
	PDOP     *float64 `json:"pdop,omitempty"`     // position dilution of precision, 0.5-99.9
	SatCount *int     `json:"satCount,omitempty"` // satellites used, 0-99
	FixType  *int     `json:"fixType,omitempty"`  // GNSS fix type, 0-5 (0=no fix, 1=dead reckoning, 2=2D, 3=3D, 4=GNSS+DR, 5=RTK fixed)
}

// Sensors represents bounded optional sensor readings.
// All values are optional; absent is distinct from zero.
type Sensors struct {
	BatteryVoltage *float64           `json:"batteryVoltage,omitempty"` // volts, 0-100
	FuelLevel      *float64           `json:"fuelLevel,omitempty"`      // percent, 0-100
	Temperature    *float64           `json:"temperature,omitempty"`    // celsius, -50 to 150
	Odometer       *float64           `json:"odometer,omitempty"`       // kilometers, >=0
	EngineHours    *float64           `json:"engineHours,omitempty"`    // hours, >=0
	RPM            *int               `json:"rpm,omitempty"`            // revolutions per minute, 0-20000
	Custom         map[string]float64 `json:"custom,omitempty"`         // max 10 entries, keys [a-zA-Z0-9_]{1,32}, values finite
}

// EnvelopeValidationError wraps validation failures.
type EnvelopeValidationError struct {
	Field string
	Msg   string
}

func (e *EnvelopeValidationError) Error() string {
	return "envelope validation: " + e.Field + ": " + e.Msg
}

// ErrUnsupportedVersion is returned for unknown envelope versions.
var ErrUnsupportedVersion = errors.New("unsupported envelope version")

// ErrWireIdentityRejected is returned when tenant/device are supplied in wire payload.
var ErrWireIdentityRejected = errors.New("wire tenant/device rejected; identity from authenticated context only")

// It does NOT persist; it only returns the normalized contract.
// Identity arguments are supplied by the caller; this function does not authenticate them.
func ValidateAndNormalize(env *TelemetryEnvelope, now time.Time) (*Position, error) {
	if env == nil {
		return nil, &EnvelopeValidationError{Field: "envelope", Msg: "nil envelope"}
	}
	if env.Version != CurrentEnvelopeVersion {
		return nil, ErrUnsupportedVersion
	}

	// FixTime: required, UTC, not before 2000, not > now + 5min
	fixTime := env.FixTime.UTC()
	if fixTime.IsZero() || fixTime.Before(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) || fixTime.After(now.Add(5*time.Minute)) {
		return nil, &EnvelopeValidationError{Field: "fixTime", Msg: "invalid or out of range"}
	}

	// DeviceTime: optional, if present must be UTC, not before 2000, not > now + 5min
	if env.DeviceTime != nil {
		dt := env.DeviceTime.UTC()
		if dt.IsZero() || dt.Before(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)) || dt.After(now.Add(5*time.Minute)) {
			return nil, &EnvelopeValidationError{Field: "deviceTime", Msg: "invalid or out of range"}
		}
	}

	// Latitude/Longitude: required, WGS84 degrees
	if math.IsNaN(env.Latitude) || math.IsNaN(env.Longitude) ||
		math.IsInf(env.Latitude, 0) || math.IsInf(env.Longitude, 0) ||
		env.Latitude < -90 || env.Latitude > 90 ||
		env.Longitude < -180 || env.Longitude > 180 {
		return nil, &EnvelopeValidationError{Field: "latLon", Msg: "invalid WGS84 coordinates"}
	}

	// SpeedKPH: optional, if present must be finite and 0-1000 km/h
	if env.SpeedKPH != nil {
		if math.IsNaN(*env.SpeedKPH) || math.IsInf(*env.SpeedKPH, 0) || *env.SpeedKPH < 0 || *env.SpeedKPH > 1000 {
			return nil, &EnvelopeValidationError{Field: "speedKph", Msg: "out of range 0-1000"}
		}
	}

	// Quality: optional, bounded
	if env.Quality != nil {
		if err := validateQuality(env.Quality); err != nil {
			return nil, err
		}
	}

	// Sensors: optional, bounded
	if env.Sensors != nil {
		if err := validateSensors(env.Sensors); err != nil {
			return nil, err
		}
	}

	latitude, longitude := env.Latitude, env.Longitude
	speedKPH := env.SpeedKPH
	if speedKPH != nil {
		speed := *speedKPH
		speedKPH = &speed
	}
	if latitude == 0 {
		latitude = 0
	}
	if longitude == 0 {
		longitude = 0
	}
	if speedKPH != nil && *speedKPH == 0 {
		*speedKPH = 0
	}
	return &Position{FixTime: fixTime.Truncate(time.Microsecond), Latitude: &latitude, Longitude: &longitude, SpeedKPH: speedKPH}, nil
}

func validateQuality(q *Quality) error {
	if q.HDOP != nil && (math.IsNaN(*q.HDOP) || math.IsInf(*q.HDOP, 0) || *q.HDOP < 0.5 || *q.HDOP > 99.9) {
		return &EnvelopeValidationError{Field: "quality.hdop", Msg: "out of range 0.5-99.9"}
	}
	if q.VDOP != nil && (math.IsNaN(*q.VDOP) || math.IsInf(*q.VDOP, 0) || *q.VDOP < 0.5 || *q.VDOP > 99.9) {
		return &EnvelopeValidationError{Field: "quality.vdop", Msg: "out of range 0.5-99.9"}
	}
	if q.PDOP != nil && (math.IsNaN(*q.PDOP) || math.IsInf(*q.PDOP, 0) || *q.PDOP < 0.5 || *q.PDOP > 99.9) {
		return &EnvelopeValidationError{Field: "quality.pdop", Msg: "out of range 0.5-99.9"}
	}
	if q.SatCount != nil && (*q.SatCount < 0 || *q.SatCount > 99) {
		return &EnvelopeValidationError{Field: "quality.satCount", Msg: "out of range 0-99"}
	}
	if q.FixType != nil && (*q.FixType < 0 || *q.FixType > 5) {
		return &EnvelopeValidationError{Field: "quality.fixType", Msg: "out of range 0-5"}
	}
	return nil
}

func validateSensors(s *Sensors) error {
	if s.BatteryVoltage != nil && (math.IsNaN(*s.BatteryVoltage) || math.IsInf(*s.BatteryVoltage, 0) || *s.BatteryVoltage < 0 || *s.BatteryVoltage > 100) {
		return &EnvelopeValidationError{Field: "sensors.batteryVoltage", Msg: "out of range 0-100"}
	}
	if s.FuelLevel != nil && (math.IsNaN(*s.FuelLevel) || math.IsInf(*s.FuelLevel, 0) || *s.FuelLevel < 0 || *s.FuelLevel > 100) {
		return &EnvelopeValidationError{Field: "sensors.fuelLevel", Msg: "out of range 0-100"}
	}
	if s.Temperature != nil && (math.IsNaN(*s.Temperature) || math.IsInf(*s.Temperature, 0) || *s.Temperature < -50 || *s.Temperature > 150) {
		return &EnvelopeValidationError{Field: "sensors.temperature", Msg: "out of range -50 to 150"}
	}
	if s.Odometer != nil && (math.IsNaN(*s.Odometer) || math.IsInf(*s.Odometer, 0) || *s.Odometer < 0) {
		return &EnvelopeValidationError{Field: "sensors.odometer", Msg: "must be >= 0"}
	}
	if s.EngineHours != nil && (math.IsNaN(*s.EngineHours) || math.IsInf(*s.EngineHours, 0) || *s.EngineHours < 0) {
		return &EnvelopeValidationError{Field: "sensors.engineHours", Msg: "must be >= 0"}
	}
	if s.RPM != nil && (*s.RPM < 0 || *s.RPM > 20000) {
		return &EnvelopeValidationError{Field: "sensors.rpm", Msg: "out of range 0-20000"}
	}
	if s.Custom != nil {
		if len(s.Custom) > 10 {
			return &EnvelopeValidationError{Field: "sensors.custom", Msg: "max 10 entries"}
		}
		for k, v := range s.Custom {
			if len(k) == 0 || len(k) > 32 {
				return &EnvelopeValidationError{Field: "sensors.custom.key", Msg: "key length 1-32"}
			}
			for _, r := range k {
				if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' {
					return &EnvelopeValidationError{Field: "sensors.custom.key", Msg: "key must match [a-zA-Z0-9_]"}
				}
			}
			if math.IsNaN(v) || math.IsInf(v, 0) {
				return &EnvelopeValidationError{Field: "sensors.custom.value", Msg: "value must be finite"}
			}
		}
	}
	return nil
}

// DecodeEnvelopeStrict decodes JSON with exact field spelling and rejects unknown fields.
func DecodeEnvelopeStrict(body []byte) (*TelemetryEnvelope, error) {
	if len(body) > MaxEnvelopeSize {
		return nil, &EnvelopeValidationError{Field: "envelope", Msg: "payload too large"}
	}
	if err := validateJSONTokens(body); err != nil {
		return nil, &EnvelopeValidationError{Field: "envelope", Msg: err.Error()}
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, &EnvelopeValidationError{Field: "envelope", Msg: "invalid JSON"}
	}
	for _, key := range []string{"latitude", "longitude"} {
		value, ok := raw[key]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, &EnvelopeValidationError{Field: key, Msg: "required and cannot be null"}
		}
	}
	if _, ok := raw["tenantId"]; ok {
		return nil, ErrWireIdentityRejected
	}
	if _, ok := raw["deviceId"]; ok {
		return nil, ErrWireIdentityRejected
	}
	var env TelemetryEnvelope
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		return nil, &EnvelopeValidationError{Field: "envelope", Msg: err.Error()}
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, &EnvelopeValidationError{Field: "envelope", Msg: "trailing JSON"}
	}
	return &env, nil
}

func validateJSONTokens(body []byte) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	var walk func(string) error
	walk = func(objectKind string) error {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			keys := make(map[string]struct{})
			for dec.More() {
				keyToken, err := dec.Token()
				if err != nil {
					return err
				}
				key := keyToken.(string)
				if _, exists := keys[key]; exists {
					return errors.New("duplicate object key")
				}
				keys[key] = struct{}{}
				if objectKind != "custom" {
					if err := validateExactFieldName(objectKind, key); err != nil {
						return err
					}
				}
				childKind := ""
				if objectKind == "" {
					switch key {
					case "quality":
						childKind = "quality"
					case "sensors":
						childKind = "sensors"
					}
				} else if objectKind == "sensors" && key == "custom" {
					childKind = "custom"
				}
				if objectKind == "custom" {
					value, err := dec.Token()
					if err != nil {
						return err
					}
					if _, ok := value.(float64); !ok {
						return errors.New("custom sensor value must be a number")
					}
					continue
				}
				if err := walk(childKind); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		case '[':
			for dec.More() {
				if err := walk(""); err != nil {
					return err
				}
			}
			_, err := dec.Token()
			return err
		default:
			return errors.New("invalid JSON delimiter")
		}
	}
	if err := walk(""); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}

func validateExactFieldName(objectKind, key string) error {
	var fields []string
	switch objectKind {
	case "":
		fields = []string{"version", "fixTime", "deviceTime", "latitude", "longitude", "speedKph", "quality", "sensors"}
	case "quality":
		fields = []string{"hdop", "vdop", "pdop", "satCount", "fixType"}
	case "sensors":
		fields = []string{"batteryVoltage", "fuelLevel", "temperature", "odometer", "engineHours", "rpm", "custom"}
	}
	for _, field := range fields {
		if strings.EqualFold(key, field) && key != field {
			return errors.New("field name must match exact spelling")
		}
	}
	return nil
}

// NormalizedTelemetry is the validated, normalized output contract.
// It contains the Position (for fingerprint-compatible ingest) and the
// optional quality/sensors that are NOT part of fingerprint.
// This does NOT persist; it is returned for the caller to decide next steps.
type NormalizedTelemetry struct {
	Position   *Position
	Quality    *Quality
	Sensors    *Sensors
	DeviceTime *time.Time
	FixTime    time.Time
	TenantID   string
	DeviceID   string
	ReceivedAt time.Time
}

// ValidateAndBuildNormalized is the main adapter entry point.
// It decodes strictly, validates, and returns the normalized contract.
// tenantID and deviceID MUST be resolved from authenticated token context.
// now is the server receipt time (UTC).
// This does NOT call Store.Accept; it only returns the normalized contract.
func ValidateAndBuildNormalized(body []byte, tenantID, deviceID string, now time.Time) (*NormalizedTelemetry, error) {
	if tenantID == "" || deviceID == "" {
		return nil, ErrWireIdentityRejected
	}
	env, err := DecodeEnvelopeStrict(body)
	if err != nil {
		return nil, err
	}
	pos, err := ValidateAndNormalize(env, now)
	if err != nil {
		return nil, err
	}
	var deviceTime *time.Time
	if env.DeviceTime != nil {
		dt := env.DeviceTime.UTC().Truncate(time.Microsecond)
		deviceTime = &dt
	}
	return &NormalizedTelemetry{
		Position:   pos,
		Quality:    env.Quality,
		Sensors:    env.Sensors,
		DeviceTime: deviceTime,
		FixTime:    pos.FixTime,
		TenantID:   tenantID,
		DeviceID:   deviceID,
		ReceivedAt: now.UTC().Truncate(time.Microsecond),
	}, nil
}
