// SPDX-License-Identifier: Apache-2.0
package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestListenAddressExplicitModes(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{{"", "127.0.0.1:18082"}, {"loopback", "127.0.0.1:18082"}, {"container", "0.0.0.0:18082"}, {"0.0.0.0:18082", ""}, {"public", ""}, {" container", ""}} {
		addr, err := listenAddress(tc.mode)
		if addr != tc.want || (err == nil) != (tc.want != "") {
			t.Fatalf("mode=%q addr=%q err=%v", tc.mode, addr, err)
		}
	}
}
func TestContainerReadinessProbe(t *testing.T) {
	for _, status := range []int{200, 503, 404, 302} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if status == 302 {
				w.Header().Set("Location", "/other")
			}
			if r.URL.Path == "/other" {
				w.WriteHeader(200)
				return
			}
			w.WriteHeader(status)
		}))
		err := probeReady(s.URL)
		s.Close()
		if (err == nil) != (status == 200) {
			t.Fatalf("status=%d error=%v", status, err)
		}
	}
}
