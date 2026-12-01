// SPDX-License-Identifier: Apache-2.0
package ingest

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// OsmAnd pilot accepts only explicitly supported position fields. Legacy wire IDs,
// commands and metadata are not authentication and are rejected, not discarded.
func (h *Handler) acceptOsmAnd(ctx context.Context, w http.ResponseWriter, r *http.Request, key [32]byte) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(405)
		return
	}
	if len(r.URL.RawQuery) > MaxEnvelopeSize {
		w.WriteHeader(413)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxEnvelopeSize)
	defer r.Body.Close()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			w.WriteHeader(413)
		} else {
			w.WriteHeader(400)
		}
		return
	}
	raw := r.URL.RawQuery
	if len(body) > 0 {
		if r.Method != http.MethodPost || raw != "" {
			w.WriteHeader(400)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/x-www-form-urlencoded" {
			w.WriteHeader(415)
			return
		}
		raw = string(body)
	}
	now := h.now().UTC()
	p, status := parseOsmAndPosition(raw, now)
	if status != 0 {
		write(w, status, map[string]string{"error": "invalid or unsupported OsmAnd pilot payload"})
		return
	}
	_, err = h.store.Accept(ctx, key, *p, now)
	if err != nil {
		storeError(w, err)
		return
	}
	// Legacy OsmAnd senders expect 200. Empty success body never carries commands.
	// Both new and duplicate results are acknowledged only after durable Accept.
	w.WriteHeader(http.StatusOK)
}

func parseOsmAndPosition(raw string, now time.Time) (*Position, int) {
	if len(raw) > MaxEnvelopeSize {
		return nil, 413
	}
	if raw == "" || strings.Count(raw, "&") >= 16 {
		return nil, 400
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return nil, 400
	}
	for name, items := range values {
		if len(items) != 1 || len(items[0]) == 0 || len(items[0]) > 128 {
			return nil, 400
		}
		switch name {
		case "lat", "lon", "location", "timestamp", "speed":
		default:
			return nil, 422
		}
	}
	timestamp, err := parseOsmAndTime(values.Get("timestamp"))
	if err != nil {
		return nil, 422
	}
	lat, lon := values.Get("lat"), values.Get("lon")
	_, hasLocation := values["location"]
	_, hasLat := values["lat"]
	_, hasLon := values["lon"]
	if hasLocation && (hasLat || hasLon) {
		return nil, 422
	}
	if hasLocation {
		parts := strings.Split(values.Get("location"), ",")
		if len(parts) != 2 {
			return nil, 422
		}
		lat, lon = parts[0], parts[1]
	}
	latitude, err := strconv.ParseFloat(lat, 64)
	if err != nil {
		return nil, 422
	}
	longitude, err := strconv.ParseFloat(lon, 64)
	if err != nil {
		return nil, 422
	}
	env := &TelemetryEnvelope{Version: CurrentEnvelopeVersion, FixTime: timestamp, Latitude: latitude, Longitude: longitude}
	if speed := values.Get("speed"); speed != "" {
		knots, err := strconv.ParseFloat(speed, 64)
		if err != nil {
			return nil, 422
		}
		kph := knots * 1.852
		env.SpeedKPH = &kph
	}
	pos, err := ValidateAndNormalize(env, now)
	if err != nil {
		return nil, 422
	}
	return pos, 0
}

func parseOsmAndTime(raw string) (time.Time, error) {
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		// Match the Java numeric seconds/milliseconds discriminator; reject negative
		// values before multiplying to avoid overflow. Native bounds reject old fixes.
		if n < 0 {
			return time.Time{}, errors.New("invalid timestamp")
		}
		if n < 2147483647 {
			return time.Unix(n, 0).UTC(), nil
		}
		return time.UnixMilli(n).UTC(), nil
	}
	// Explicit timezone only. Missing or timezone-less timestamps are rejected
	// to preserve stable retry identity and avoid host-local timezone ambiguity.
	return time.Parse(time.RFC3339Nano, raw)
}
