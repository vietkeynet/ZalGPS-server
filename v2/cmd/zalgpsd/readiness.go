// SPDX-License-Identifier: Apache-2.0
package main

import (
	"context"
	"net/http"
	"time"
)

// withReadiness keeps liveness independent of the database. Readiness performs
// a fresh runtime schema/role check, bounded by a deadline and one probe slot.
// It exposes no dependency diagnostics and never changes ingest authorization.
func withReadiness(next http.Handler, check func(context.Context) error) http.Handler {
	slots := make(chan struct{}, 1)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		unavailable := func() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("{\"status\":\"unavailable\",\"check\":\"readiness\"}\n"))
		}
		if check == nil || r.Context().Err() != nil {
			unavailable()
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			unavailable()
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if err := check(ctx); err != nil || ctx.Err() != nil {
			unavailable()
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{\"status\":\"ok\",\"check\":\"readiness\"}\n"))
	})
}
