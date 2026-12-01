// SPDX-License-Identifier: Apache-2.0
package ingest

import (
	"encoding/json"
	"errors"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOsmAndPositionPilot(t *testing.T) {
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	token := strings.Repeat("ab", 32)
	query := "lat=0&lon=-0&timestamp=1767225600&speed=10"
	for _, tc := range []struct {
		name, method, path, body, media, token string
		err                                    error
		duplicate                              bool
		status, calls                          int
	}{
		{"query", "GET", "/v2/osmand?" + query, "", "", token, nil, false, 200, 1},
		{"form", "POST", "/v2/osmand", query, "application/x-www-form-urlencoded", token, nil, true, 200, 1},
		{"mixed", "POST", "/v2/osmand?" + query, query, "application/x-www-form-urlencoded", token, nil, false, 400, 0},
		{"identity only", "GET", "/v2/osmand?id=test-device&" + query, "", "", "", nil, false, 401, 0},
		{"wire identity", "GET", "/v2/osmand?id=test-device&" + query, "", "", token, nil, false, 422, 0},
		{"metadata", "GET", "/v2/osmand?" + query + "&batt=0", "", "", token, nil, false, 422, 0},
		{"duplicate key", "GET", "/v2/osmand?" + query + "&lat=1", "", "", token, nil, false, 400, 0},
		{"missing timestamp", "GET", "/v2/osmand?lat=0&lon=0", "", "", token, nil, false, 422, 0},
		{"unsupported media", "POST", "/v2/osmand", "{}", "application/json", token, nil, false, 415, 0},
		{"oversize", "POST", "/v2/osmand", strings.Repeat("x", MaxEnvelopeSize+1), "application/x-www-form-urlencoded", token, nil, false, 413, 0},
		{"wrong token", "GET", "/v2/osmand?" + query, "", "", token, ErrUnauthorized, false, 401, 1},
		{"store failure", "GET", "/v2/osmand?" + query, "", "", token, errors.New("private diagnostic"), false, 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &telemetryCaptureStore{}
			store.err = tc.err
			store.duplicate = tc.duplicate
			h := New(store)
			h.now = func() time.Time { return now }
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer "+tc.token)
			if tc.media != "" {
				r.Header.Set("Content-Type", tc.media)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status || store.calls != tc.calls {
				t.Fatalf("status=%d calls=%d", w.Code, store.calls)
			}
			if w.Code == 200 {
				if w.Body.Len() != 0 {
					t.Fatal("unexpected ACK content")
				}
				if store.position.SpeedKPH == nil || math.Abs(*store.position.SpeedKPH-18.52) > 1e-12 {
					t.Fatalf("speed=%v", store.position.SpeedKPH)
				}
			}
		})
	}
}

func TestOsmAndCanonicalTimeAndPosition(t *testing.T) {
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	var baseline string
	for _, raw := range []string{"lat=0&lon=-0&timestamp=1767225600", "location=-0,0&timestamp=1767225600000", "location=0,0&timestamp=2026-01-01T07%3A00%3A00%2B07%3A00"} {
		p, status := parseOsmAndPosition(raw, now)
		if status != 0 {
			t.Fatalf("status=%d", status)
		}
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if baseline == "" {
			baseline = string(b)
		} else if baseline != string(b) {
			t.Fatalf("different canonical position %s vs %s", baseline, b)
		}
	}
	for _, raw := range []string{"lat=0&lon=0&timestamp=2026-01-01+00%3A00%3A00", "lat=0&lon=0&timestamp=1767225600&speed=-1", "lat=NaN&lon=0&timestamp=1767225600", "lat=0&lon=0&location=0,0&timestamp=1767225600", "lat=0&lon=0&timestamp=9223372036854775807"} {
		if _, status := parseOsmAndPosition(raw, now); status != 422 {
			t.Fatalf("accepted invalid fix: %q status=%d", raw, status)
		}
	}
}

func TestOsmAndRejectsLocationKeyWithCoordinates(t *testing.T) {
	now := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"lat=0&lon=0&location=&timestamp=1767225600", 400},
		{"lat=0&location=&timestamp=1767225600", 400},
		{"location=0%2C0&lat=0&timestamp=1767225600", 422},
	} {
		if _, status := parseOsmAndPosition(tc.raw, now); status != tc.want {
			t.Fatalf("conflicting location: %q status=%d want=%d", tc.raw, status, tc.want)
		}
	}
}
