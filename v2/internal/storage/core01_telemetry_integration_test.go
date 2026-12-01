package storage

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vietkeynet/ZalGPS-server/v2/internal/ingest"
)

type durableCounts struct{ inbox, outbox, positions int }

func TestTelemetryHandlerDurablePositionOnlyAcceptance(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, migrator, runtime, worker, provisioner := dbs.ctx, dbs.migrator, dbs.runtime, dbs.worker, dbs.provisioner
	var suffix, rawA, rawB [32]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(rawA[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(rawB[:]); err != nil {
		t.Fatal(err)
	}
	suffixText := hex.EncodeToString(suffix[:8])
	tenantA, tenantB := "core01-a-"+suffixText, "core01-b-"+suffixText
	tokenA, tokenB := hex.EncodeToString(rawA[:]), hex.EncodeToString(rawB[:])
	keyA, err := ingest.HashToken(tokenA)
	if err != nil {
		t.Fatal(err)
	}
	keyB, err := ingest.HashToken(tokenB)
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range []struct {
		tenant, device string
		key            [32]byte
	}{
		{tenantA, "device-a", keyA}, {tenantB, "device-b", keyB},
	} {
		if err := provisioner.Enroll(ctx, account.tenant, account.device, account.key); err != nil {
			t.Fatal(err)
		}
	}
	handler := ingest.New(runtime)
	request := func(path, token, body string) int {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code
	}
	legacy := `{"fixTime":"2026-11-27T02:00:00.123456789+02:00","latitude":-0,"longitude":0,"speedKph":-0}`
	envelope := `{"version":1,"fixTime":"2026-11-27T00:00:00.123456789Z","latitude":-0,"longitude":0,"speedKph":-0}`
	counts := func(tenant, device string) durableCounts {
		var result durableCounts
		for _, check := range []struct {
			query string
			dest  *int
		}{
			{`SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id=$1 AND device_id=$2`, &result.inbox},
			{`SELECT count(*) FROM zalgps_v2.position_outbox WHERE tenant_id=$1 AND device_id=$2`, &result.outbox},
			{`SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id=$1 AND device_id=$2`, &result.positions},
		} {
			if err := migrator.pool.QueryRow(ctx, check.query, tenant, device).Scan(check.dest); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	beforeA, beforeB := counts(tenantA, "device-a"), counts(tenantB, "device-b")
	if beforeA != (durableCounts{}) || beforeB != (durableCounts{}) {
		t.Fatalf("tenant/device fixtures not empty initially: A=%+v B=%+v", beforeA, beforeB)
	}
	if status := request("/v2/positions", tokenA, legacy); status != 202 {
		t.Fatalf("legacy accepted status=%d", status)
	}
	if got := counts(tenantA, "device-a"); got != (durableCounts{1, 1, 1}) {
		t.Fatalf("202 before durable triad: %+v", got)
	}
	if status := request("/v2/telemetry", tokenA, envelope); status != 200 {
		t.Fatalf("equivalent telemetry retry status=%d", status)
	}
	absentSpeed := `{"version":1,"fixTime":"2026-11-27T00:00:00.223456789Z","latitude":1,"longitude":2}`
	zeroSpeed := `{"version":1,"fixTime":"2026-11-27T00:00:00.223456789Z","latitude":1,"longitude":2,"speedKph":0}`
	if status := request("/v2/telemetry", tokenA, absentSpeed); status != 202 {
		t.Fatalf("absent speed status=%d", status)
	}
	if status := request("/v2/telemetry", tokenA, zeroSpeed); status != 202 {
		t.Fatalf("zero speed distinct identity status=%d", status)
	}
	canonical := `{"version":1,"fixTime":"2026-11-27T00:00:00.323456789Z","latitude":0,"longitude":-0,"speedKph":0}`
	negativeZero := `{"version":1,"fixTime":"2026-11-27T00:00:00.323456789Z","latitude":-0,"longitude":0,"speedKph":-0}`
	if status := request("/v2/telemetry", tokenA, canonical); status != 202 {
		t.Fatalf("canonical zero status=%d", status)
	}
	if status := request("/v2/telemetry", tokenA, negativeZero); status != 200 {
		t.Fatalf("negative zero retry status=%d", status)
	}
	if status := request("/v2/telemetry", tokenB, envelope); status != 202 {
		t.Fatalf("other device same payload status=%d", status)
	}
	beforeMetadataA, beforeMetadataB := counts(tenantA, "device-a"), counts(tenantB, "device-b")
	if beforeMetadataA != (durableCounts{4, 4, 4}) || beforeMetadataB != (durableCounts{1, 1, 1}) {
		t.Fatalf("unexpected scoped durable counts: A=%+v B=%+v", beforeMetadataA, beforeMetadataB)
	}
	for _, body := range []string{
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"deviceTime":"2026-11-27T00:00:00Z"}`,
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"quality":{"satCount":0}}`,
		`{"version":1,"fixTime":"2026-11-27T00:00:00Z","latitude":0,"longitude":0,"sensors":{"fuelLevel":0}}`,
	} {
		if status := request("/v2/telemetry", tokenA, body); status != 422 {
			t.Fatalf("metadata status=%d body=%s", status, body)
		}
		if counts(tenantA, "device-a") != beforeMetadataA || counts(tenantB, "device-b") != beforeMetadataB {
			t.Fatalf("metadata rejection wrote database rows: %s", body)
		}
	}
	if status := request("/v2/telemetry", strings.Repeat("c3", 32), envelope); status != 401 {
		t.Fatalf("wrong token status=%d", status)
	}
	if counts(tenantA, "device-a") != beforeMetadataA || counts(tenantB, "device-b") != beforeMetadataB {
		t.Fatal("invalid token rejection wrote database rows")
	}
	if err := provisioner.Revoke(ctx, tenantA, "device-a"); err != nil {
		t.Fatal(err)
	}
	if status := request("/v2/telemetry", tokenA, envelope); status != 401 {
		t.Fatalf("revoked token status=%d", status)
	}
	if counts(tenantA, "device-a") != beforeMetadataA || counts(tenantB, "device-b") != beforeMetadataB {
		t.Fatal("revoked token rejection wrote database rows")
	}

	// HTTP acceptance commits completed receipts; replay path uses existing inbox fixture machinery.
	lateBody := `{"version":1,"fixTime":"2026-11-26T00:00:00Z","latitude":8,"longitude":9}`
	if status := request("/v2/telemetry", tokenB, lateBody); status != 202 {
		t.Fatalf("replay fixture position status=%d", status)
	}
	var fixTime time.Time
	if err := migrator.pool.QueryRow(ctx, `SELECT fix_time FROM zalgps_v2.positions WHERE tenant_id=$1 AND device_id=$2 AND latitude=8`, tenantB, "device-b").Scan(&fixTime); err != nil {
		t.Fatal(err)
	}
	fixTime = fixTime.UTC().Truncate(time.Microsecond)
	lat, lon := 8.0, 9.0
	pos := ingest.Position{FixTime: fixTime, Latitude: &lat, Longitude: &lon}
	positionJSON, err := json.Marshal(pos)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := sha256.Sum256(positionJSON)
	if tag, err := migrator.pool.Exec(ctx, `UPDATE zalgps_v2.device_inbox SET status='pending',processed_at=NULL,next_retry_at=clock_timestamp() WHERE tenant_id=$1 AND device_id=$2 AND event_key=$3`, tenantB, "device-b", fingerprint[:]); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("rewind replay fixture: rows=%d err=%v", tag.RowsAffected(), err)
	}
	if results, err := worker.DrainInbox(ctx, 10, 3, 100*time.Millisecond); err != nil || len(results) != 1 || results[0].Outcome != "completed" {
		t.Fatalf("HTTP payload replay: %v %v", results, err)
	}
	if status := request("/v2/telemetry", tokenB, lateBody); status != 200 {
		t.Fatalf("replayed event retry status=%d", status)
	}
	var inboxStatus string
	if err := migrator.pool.QueryRow(ctx, `SELECT status FROM zalgps_v2.device_inbox WHERE tenant_id=$1 AND device_id=$2 AND event_key=$3`, tenantB, "device-b", fingerprint[:]).Scan(&inboxStatus); err != nil || inboxStatus != "completed" {
		t.Fatalf("replay inbox status=%q err=%v", inboxStatus, err)
	}
	var registrySource, registryStatus string
	if err := migrator.pool.QueryRow(ctx, `SELECT source,inbox_status FROM zalgps_v2.event_registry WHERE tenant_id=$1 AND device_id=$2 AND fingerprint=$3`, tenantB, "device-b", fingerprint[:]).Scan(&registrySource, &registryStatus); err != nil || registrySource != "both" || registryStatus != "completed" {
		t.Fatalf("replay registry source=%q status=%q err=%v", registrySource, registryStatus, err)
	}
	if got := counts(tenantB, "device-b"); got != (durableCounts{2, 2, 2}) {
		t.Fatalf("replay duplicated/missed durable rows: %+v", got)
	}
}

func TestOsmAndDurableParityAndIsolation(t *testing.T) {
	dbs := roleTestDB(t)
	ctx, migrator, runtime, provisioner := dbs.ctx, dbs.migrator, dbs.runtime, dbs.provisioner
	var suffix, rawA, rawB [32]byte
	for _, value := range []*[32]byte{&suffix, &rawA, &rawB} {
		if _, err := rand.Read(value[:]); err != nil {
			t.Fatal(err)
		}
	}
	suffixText := hex.EncodeToString(suffix[:8])
	tenantA, tenantB := "osmand-a-"+suffixText, "osmand-b-"+suffixText
	tokenA, tokenB := hex.EncodeToString(rawA[:]), hex.EncodeToString(rawB[:])
	keyA, err := ingest.HashToken(tokenA)
	if err != nil {
		t.Fatal(err)
	}
	keyB, err := ingest.HashToken(tokenB)
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range []struct {
		tenant, device string
		key            [32]byte
	}{{tenantA, "device-a", keyA}, {tenantB, "device-b", keyB}} {
		if err := provisioner.Enroll(ctx, account.tenant, account.device, account.key); err != nil {
			t.Fatal(err)
		}
	}
	handler := ingest.New(runtime)
	request := func(method, path, token, body, contentType string) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	counts := func(tenant, device string) durableCounts {
		var result durableCounts
		for _, check := range []struct {
			query string
			dest  *int
		}{
			{`SELECT count(*) FROM zalgps_v2.device_inbox WHERE tenant_id=$1 AND device_id=$2`, &result.inbox},
			{`SELECT count(*) FROM zalgps_v2.position_outbox WHERE tenant_id=$1 AND device_id=$2`, &result.outbox},
			{`SELECT count(*) FROM zalgps_v2.positions WHERE tenant_id=$1 AND device_id=$2`, &result.positions},
		} {
			if err := migrator.pool.QueryRow(ctx, check.query, tenant, device).Scan(check.dest); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	beforeA, beforeB := counts(tenantA, "device-a"), counts(tenantB, "device-b")
	if beforeA != (durableCounts{}) || beforeB != (durableCounts{}) {
		t.Fatalf("nonempty initial fixtures: A=%+v B=%+v", beforeA, beforeB)
	}
	native := `{"fixTime":"2026-11-27T00:00:00.123456789Z","latitude":-0,"longitude":0}`
	query := "/v2/osmand?lat=0&lon=-0&timestamp=2026-11-27T00%3A00%3A00.123456789Z"
	if status, _ := request("POST", "/v2/positions", tokenA, native, "application/json"); status != 202 {
		t.Fatalf("native status=%d", status)
	}
	if got := counts(tenantA, "device-a"); got != (durableCounts{1, 1, 1}) {
		t.Fatalf("native durable counts=%+v", got)
	}
	if status, body := request("GET", query, tokenA, "", ""); status != 200 || body != "" {
		t.Fatalf("OsmAnd retry status=%d body=%q", status, body)
	}
	if got := counts(tenantA, "device-a"); got != (durableCounts{1, 1, 1}) {
		t.Fatalf("cross-endpoint retry changed durable counts=%+v", got)
	}
	var storedFingerprint []byte
	if err := migrator.pool.QueryRow(ctx, `SELECT fingerprint FROM zalgps_v2.positions WHERE tenant_id=$1 AND device_id=$2`, tenantA, "device-a").Scan(&storedFingerprint); err != nil {
		t.Fatal(err)
	}
	lat, lon := 0.0, 0.0
	positionJSON, err := json.Marshal(ingest.Position{FixTime: time.Date(2026, 11, 27, 0, 0, 0, 123456000, time.UTC), Latitude: &lat, Longitude: &lon})
	if err != nil {
		t.Fatal(err)
	}
	wantFingerprint := sha256.Sum256(positionJSON)
	if !bytes.Equal(storedFingerprint, wantFingerprint[:]) {
		t.Fatalf("stored fingerprint does not match canonical normalized position")
	}
	if status, _ := request("GET", query, strings.Repeat("c3", 32), "", ""); status != 401 {
		t.Fatalf("wrong token status=%d", status)
	}
	if err := provisioner.Revoke(ctx, tenantA, "device-a"); err != nil {
		t.Fatal(err)
	}
	if status, _ := request("GET", query, tokenA, "", ""); status != 401 {
		t.Fatalf("revoked token status=%d", status)
	}
	metadata := query + "&batt=0"
	if status, _ := request("GET", metadata, tokenB, "", ""); status != 422 {
		t.Fatalf("metadata status=%d", status)
	}
	if got := counts(tenantA, "device-a"); got != (durableCounts{1, 1, 1}) {
		t.Fatalf("invalid/revoked requests changed tenant A: %+v", got)
	}
	if got := counts(tenantB, "device-b"); got != (durableCounts{}) {
		t.Fatalf("rejected metadata wrote tenant B: %+v", got)
	}
	if status, body := request("GET", query, tokenB, "", ""); status != 200 || body != "" {
		t.Fatalf("same position durable acceptance status=%d body=%q", status, body)
	}
	if got := counts(tenantB, "device-b"); got != (durableCounts{1, 1, 1}) {
		t.Fatalf("tenant B durable counts=%+v", got)
	}
	// Verify the reverse path: an OsmAnd form creates a fix with speed,
	// then native HTTP retries the same canonical fix without another write.
	if status, body := request("POST", "/v2/osmand", tokenB, "lat=1&lon=2&timestamp=2026-11-27T00%3A02%3A00Z&speed=10", "application/x-www-form-urlencoded"); status != 200 || body != "" {
		t.Fatalf("OsmAnd form status=%d body=%q", status, body)
	}
	nativeSpeed := `{"fixTime":"2026-11-27T00:02:00Z","latitude":1,"longitude":2,"speedKph":18.52}`
	if status, _ := request("POST", "/v2/positions", tokenB, nativeSpeed, "application/json"); status != 200 {
		t.Fatalf("native speed retry status=%d", status)
	}
	if got := counts(tenantB, "device-b"); got != (durableCounts{2, 2, 2}) {
		t.Fatalf("reverse parity counts=%+v", got)
	}
	if status, body := request("GET", "/v2/positions/latest", tokenB, "", ""); status != 200 {
		t.Fatalf("latest status=%d", status)
	} else {
		var record ingest.Record
		if err := json.Unmarshal([]byte(body), &record); err != nil || record.TenantID != tenantB || record.DeviceID != "device-b" || record.SpeedKPH == nil || *record.SpeedKPH != 18.52 || !record.FixTime.Equal(time.Date(2026, 11, 27, 0, 2, 0, 0, time.UTC)) {
			t.Fatalf("latest projection invalid: %v", err)
		}
	}
	// runtime is a disposable test pool; Close is safe if cleanup closes it again.
	runtime.Close()
	beforeFailureA, beforeFailureB := counts(tenantA, "device-a"), counts(tenantB, "device-b")
	failureQuery := "/v2/osmand?lat=1&lon=2&timestamp=2026-11-27T00%3A01%3A00Z"
	if status, body := request("GET", failureQuery, tokenB, "", ""); status != 503 || body != "{\"error\":\"temporarily unavailable\"}\n" {
		t.Fatalf("runtime connection failure status=%d body=%q", status, body)
	}
	if gotA, gotB := counts(tenantA, "device-a"), counts(tenantB, "device-b"); gotA != beforeFailureA || gotB != beforeFailureB {
		t.Fatalf("runtime connection failure changed durable counts: A=%+v B=%+v", gotA, gotB)
	}
}
