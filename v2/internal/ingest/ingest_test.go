package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeStore struct {
	err       error
	duplicate bool
	calls     int
}

func (f *fakeStore) Accept(_ context.Context, _ [32]byte, _ Position, _ time.Time) (bool, error) {
	f.calls++
	return !f.duplicate, f.err
}
func (f *fakeStore) Latest(context.Context, [32]byte) (Record, error) { return Record{}, f.err }
func TestIngest(t *testing.T) {
	token := strings.Repeat("ab", 32)
	good := `{"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"speedKph":0}`
	cases := []struct {
		name, key, body string
		err             error
		duplicate       bool
		status, calls   int
	}{
		{"no token", "", good, nil, false, 401, 0},
		{"invalid coordinate", token, strings.Replace(good, "latitude\":0", "latitude\":91", 1), nil, false, 422, 0},
		{"missing coordinate", token, `{"fixTime":"2026-11-27T00:00:00Z","longitude":0}`, nil, false, 422, 0},
		{"spoof tenant", token, strings.Replace(good, "{", `{"tenantId":"other",`, 1), nil, false, 400, 0},
		{"extra JSON", token, good + "{}", nil, false, 400, 0},
		{"oversized", token, good + strings.Repeat(" ", 5000), nil, false, 413, 0},
		{"valid", token, good, nil, false, 202, 1},
		{"duplicate", token, good, nil, true, 200, 1},
		{"unauthorized", token, good, ErrUnauthorized, false, 401, 1},
		{"storage error", token, good, errors.New("internal diagnostic"), false, 503, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeStore{err: tc.err, duplicate: tc.duplicate}
			h := New(f)
			h.now = func() time.Time { return time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC) }
			r := httptest.NewRequest("POST", "/v2/positions", strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer "+tc.key)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || f.calls != tc.calls {
				t.Fatalf("got %d calls %d want %d calls %d", w.Code, f.calls, tc.status, tc.calls)
			}
			if strings.Contains(w.Body.String(), "internal diagnostic") {
				t.Fatal("leaked error")
			}
		})
	}
}
func TestTelemetryAdapterStandaloneAndPositionCompatibility(t *testing.T) {
	nowLocal := time.Date(2026, 11, 27, 4, 30, 0, 0, time.FixedZone("test", 3*60*60))
	now := nowLocal.UTC()
	body := []byte(`{"version":1,"fixTime":"2026-11-27T00:30:00-01:00","deviceTime":"2026-11-27T02:00:00+02:00","latitude":0,"longitude":0,"speedKph":0,"quality":{"satCount":0},"sensors":{"fuelLevel":0}}`)
	first, err := ValidateAndBuildNormalized(body, "tenant-auth", "device-auth", nowLocal)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ValidateAndBuildNormalized(body, "tenant-auth", "device-auth", nowLocal)
	if err != nil {
		t.Fatal(err)
	}
	if first.FixTime != time.Date(2026, 11, 27, 1, 30, 0, 0, time.UTC) || first.FixTime.Location() != time.UTC || first.DeviceTime == nil || !first.DeviceTime.Equal(time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)) || first.DeviceTime.Location() != time.UTC {
		t.Fatalf("fix/device times not normalized to UTC: %+v", first)
	}
	if !first.ReceivedAt.Equal(now) || first.ReceivedAt.Location() != time.UTC {
		t.Fatalf("receipt time not normalized to UTC: %v", first.ReceivedAt)
	}
	if first.TenantID != "tenant-auth" || first.DeviceID != "device-auth" || first.Position.SpeedKPH == nil || *first.Position.SpeedKPH != 0 || first.Quality.SatCount == nil || *first.Quality.SatCount != 0 || first.Sensors.FuelLevel == nil || *first.Sensors.FuelLevel != 0 {
		t.Fatalf("authenticated scope or optional zero lost: %+v", first)
	}
	positionJSON, err := json.Marshal(first.Position)
	if err != nil {
		t.Fatal(err)
	}
	secondJSON, err := json.Marshal(second.Position)
	if err != nil {
		t.Fatal(err)
	}
	if string(positionJSON) != string(secondJSON) {
		t.Fatal("repeated normalized fix changed Position JSON")
	}
	// Late fixes remain valid adapter output; monotonic latest policy belongs downstream.
	late := []byte(`{"version":1,"fixTime":"2026-11-26T00:00:00Z","latitude":0,"longitude":0}`)
	if _, err := ValidateAndBuildNormalized(late, "tenant-auth", "device-auth", now); err != nil {
		t.Fatalf("late fix rejected by adapter: %v", err)
	}
	// Replay compatibility stays in existing Handler -> Store.Accept; adapter does not ingest.
	f := &fakeStore{}
	h := New(f)
	h.now = func() time.Time { return now }
	r := httptest.NewRequest("POST", "/v2/positions", strings.NewReader(`{"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"speedKph":0}`))
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("ab", 32))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 202 || f.calls != 1 {
		t.Fatalf("existing handler changed: status=%d calls=%d", w.Code, f.calls)
	}
}

func TestTelemetryAdapterRejectsWireIdentityUnknownVersionAndBounds(t *testing.T) {
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	base := `"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0`
	for _, tc := range []struct {
		name string
		body string
		want error
	}{
		{"tenant wire identity", `{"version":1,"tenantId":"wire","fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`, ErrWireIdentityRejected},
		{"device wire identity", `{"version":1,"deviceId":"wire","fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`, ErrWireIdentityRejected},
		{"unknown field rejected", `{"version":1,"extra":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`, nil},
		{"unsupported version", `{"version":2,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`, ErrUnsupportedVersion},
		{"oversized body", `{` + base + `,"padding":"` + strings.Repeat("x", MaxEnvelopeSize) + `"}`, nil},
		{"quality upper bound", `{` + base + `,"quality":{"satCount":100}}`, nil},
		{"sensor lower bound", `{` + base + `,"sensors":{"fuelLevel":-1}}`, nil},
		{"custom entry count", `{` + base + `,"sensors":{"custom":{"a":1,"b":2,"c":3,"d":4,"e":5,"f":6,"g":7,"h":8,"i":9,"j":10,"k":11}}}`, nil},
		{"custom key", `{` + base + `,"sensors":{"custom":{"bad-key":1}}}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateAndBuildNormalized([]byte(tc.body), "tenant-auth", "device-auth", now)
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.want == nil {
				var validationErr *EnvelopeValidationError
				if !errors.As(err, &validationErr) {
					t.Fatalf("got %v, want EnvelopeValidationError", err)
				}
			}
		})
	}
	for _, scope := range [][2]string{{"", "device-auth"}, {"tenant-auth", ""}} {
		if _, err := ValidateAndBuildNormalized([]byte("{"+base+"}"), scope[0], scope[1], now); !errors.Is(err, ErrWireIdentityRejected) {
			t.Fatalf("empty authenticated scope accepted %q/%q: %v", scope[0], scope[1], err)
		}
	}
}

func TestTelemetryAdapterPreservesAbsentOptionalFields(t *testing.T) {
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	body := []byte(`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`)
	got, err := ValidateAndBuildNormalized(body, "tenant-auth", "device-auth", now)
	if err != nil {
		t.Fatal(err)
	}
	if got.DeviceTime != nil || got.Position.SpeedKPH != nil || got.Quality != nil || got.Sensors != nil {
		t.Fatalf("absent optional fields populated: %+v", got)
	}
}

func TestTelemetryAdapterRejectsQualityAndSensorValues(t *testing.T) {
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	for _, body := range []string{
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"quality":{"hdop":100}}`,
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"sensors":{"temperature":151}}`,
	} {
		if _, err := ValidateAndBuildNormalized([]byte(body), "tenant-auth", "device-auth", now); err == nil {
			t.Fatalf("out-of-range payload accepted: %s", body)
		}
	}
}

func TestTelemetryAdapterStrictJSONKeysAndImmutability(t *testing.T) {
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	valid := `{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`
	for _, body := range []string{
		`{"version":1,"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`,
		`{"version":1,"quality":{"hdop":1,"hdop":2},"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`,
		`{"version":1,"sensors":{"custom":{"x":1,"x":2}},"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`,
		`{"version":1,"sensors":{"RPM":2},"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`,
		`{"version":1,"sensors":{"custom":{"rpm":null}},"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`,
	} {
		if _, err := ValidateAndBuildNormalized([]byte(body), "tenant-auth", "device-auth", now); err == nil {
			t.Fatalf("invalid JSON keys accepted: %s", body)
		}
	}
	if _, err := ValidateAndBuildNormalized([]byte(valid), "tenant-auth", "device-auth", now); err != nil {
		t.Fatalf("valid fields rejected: %v", err)
	}
	customKey := `{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"sensors":{"custom":{"RPM":2}}}`
	if _, err := ValidateAndBuildNormalized([]byte(customKey), "tenant-auth", "device-auth", now); err != nil {
		t.Fatalf("custom sensor key rejected: %v", err)
	}
	zero := math.Copysign(0, -1)
	speed := math.Copysign(0, -1)
	env := &TelemetryEnvelope{Version: 1, FixTime: now, Latitude: zero, Longitude: zero, SpeedKPH: &speed}
	_, err := ValidateAndNormalize(env, now)
	if err != nil {
		t.Fatal(err)
	}
	if !math.Signbit(env.Latitude) || !math.Signbit(env.Longitude) || !math.Signbit(*env.SpeedKPH) {
		t.Fatal("normalization mutated caller-owned values")
	}
}

func TestTelemetryAdapterRejectsMissingOrNullCoordinates(t *testing.T) {
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	for _, body := range []string{
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","longitude":0}`,
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0}`,
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":null,"longitude":0}`,
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":null}`,
	} {
		if _, err := ValidateAndBuildNormalized([]byte(body), "tenant-auth", "device-auth", now); err == nil {
			t.Fatalf("missing/null coordinate accepted: %s", body)
		}
	}
	if _, err := ValidateAndBuildNormalized([]byte(`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`), "tenant-auth", "device-auth", now); err != nil {
		t.Fatalf("explicit zero coordinates rejected: %v", err)
	}
}

type telemetryCaptureStore struct {
	fakeStore
	key      [32]byte
	position Position
}

func (f *telemetryCaptureStore) Accept(_ context.Context, key [32]byte, p Position, _ time.Time) (bool, error) {
	f.calls++
	f.key, f.position = key, p
	return !f.duplicate, f.err
}

func TestTelemetryHandlerPositionOnlyParity(t *testing.T) {
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	token := strings.Repeat("ab", 32)
	legacy := `{"fixTime":"2026-11-27T00:00:00.123456789+02:00","latitude":-0,"longitude":0,"speedKph":-0}`
	envelope := `{"version":1,"fixTime":"2026-11-27T00:00:00.123456789+02:00","latitude":-0,"longitude":0,"speedKph":-0}`
	post := func(path, bearer, body string, duplicate bool) (*httptest.ResponseRecorder, *telemetryCaptureStore) {
		store := &telemetryCaptureStore{}
		store.duplicate = duplicate
		h := New(store)
		h.now = func() time.Time { return now }
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+bearer)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w, store
	}
	legacyResponse, legacyStore := post("/v2/positions", token, legacy, false)
	envelopeResponse, envelopeStore := post("/v2/telemetry", token, envelope, false)
	if legacyResponse.Code != 202 || envelopeResponse.Code != 202 {
		t.Fatalf("success status legacy=%d telemetry=%d", legacyResponse.Code, envelopeResponse.Code)
	}
	if legacyStore.key != envelopeStore.key || legacyStore.key != mustHashToken(t, token) {
		t.Fatal("legacy and telemetry token hashes differ")
	}
	legacyJSON, err := json.Marshal(legacyStore.position)
	if err != nil {
		t.Fatal(err)
	}
	envelopeJSON, err := json.Marshal(envelopeStore.position)
	if err != nil {
		t.Fatal(err)
	}
	if string(legacyJSON) != string(envelopeJSON) || legacyStore.position.FixTime.Nanosecond() != 123456000 {
		t.Fatalf("normalized positions differ: legacy=%s telemetry=%s", legacyJSON, envelopeJSON)
	}
	if legacyStore.position.Latitude == nil || math.Signbit(*legacyStore.position.Latitude) || legacyStore.position.SpeedKPH == nil || math.Signbit(*legacyStore.position.SpeedKPH) {
		t.Fatal("negative zero was not canonicalized")
	}
	duplicateResponse, duplicateStore := post("/v2/telemetry", token, envelope, true)
	if duplicateResponse.Code != 200 || duplicateStore.calls != 1 {
		t.Fatalf("duplicate status=%d calls=%d", duplicateResponse.Code, duplicateStore.calls)
	}
	for _, body := range []string{
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"quality":{"satCount":0}}`,
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"deviceTime":"2026-11-27T00:00:00Z"}`,
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"sensors":{"fuelLevel":0}}`,
	} {
		w, store := post("/v2/telemetry", token, body, false)
		if w.Code != 422 || store.calls != 0 {
			t.Fatalf("metadata accepted: status=%d calls=%d body=%s", w.Code, store.calls, body)
		}
	}
	for _, body := range []string{
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0}`,
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"speedKph":0}`,
	} {
		w, store := post("/v2/telemetry", token, body, false)
		if w.Code != 202 || store.calls != 1 {
			t.Fatalf("optional speed body status=%d calls=%d", w.Code, store.calls)
		}
		if strings.Contains(body, "speedKph") != (store.position.SpeedKPH != nil) {
			t.Fatalf("optional speed presence lost: %+v", store.position)
		}
	}
	wrongTokenResponse, wrongTokenStore := post("/v2/telemetry", "not-a-token", envelope, false)
	if wrongTokenResponse.Code != 401 || wrongTokenStore.calls != 0 {
		t.Fatalf("invalid token status=%d calls=%d", wrongTokenResponse.Code, wrongTokenStore.calls)
	}
}

func mustHashToken(t *testing.T, token string) [32]byte {
	t.Helper()
	key, err := HashToken(token)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
