// SPDX-License-Identifier: Apache-2.0
package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReadinessOutageRecoveryAndLiveness(t *testing.T) {
	calls := 0
	unavailable := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := withReadiness(next, func(ctx context.Context) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("missing deadline")
		}
		if unavailable {
			return errors.New("private database detail")
		}
		return nil
	})
	request := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	if w := request("GET", "/readyz"); w.Code != 200 || !strings.Contains(w.Body.String(), "readiness") {
		t.Fatalf("ready status=%d", w.Code)
	}
	unavailable = true
	if w := request("GET", "/readyz"); w.Code != 503 || strings.Contains(w.Body.String(), "private") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("outage status=%d body=%s", w.Code, w.Body)
	}
	if w := request("GET", "/healthz"); w.Code != 200 || calls != 2 {
		t.Fatalf("liveness coupled to readiness: %d %d", w.Code, calls)
	}
	if w := request("POST", "/readyz"); w.Code != 405 || calls != 2 || w.Header().Get("Allow") != "GET" {
		t.Fatal("method gate failed")
	}
	unavailable = false
	if w := request("GET", "/readyz"); w.Code != 200 || calls != 3 {
		t.Fatal("recovery failed")
	}
}

func TestReadinessBoundsConcurrentProbeAndCancellation(t *testing.T) {
	started := make(chan struct{}, 1)
	done := make(chan int, 1)
	h := withReadiness(http.NotFoundHandler(), func(ctx context.Context) error { started <- struct{}{}; <-ctx.Done(); return ctx.Err() })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil).WithContext(ctx))
		done <- w.Code
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("probe did not start")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil))
	if w.Code != 503 {
		t.Fatalf("concurrent probe status=%d", w.Code)
	}
	cancel()
	select {
	case status := <-done:
		if status != 503 {
			t.Fatalf("canceled status=%d", status)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("probe did not cancel")
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil).WithContext(ctx))
	if w.Code != 503 {
		t.Fatal("canceled context accepted")
	}
}
