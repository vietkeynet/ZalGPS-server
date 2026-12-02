// SPDX-License-Identifier: Apache-2.0
package main

import (
	"errors"
	"net/http"
	"time"
)

// The default stays loopback-only. Container mode requires a separately
// reviewed isolated network and must not publish the port to the host.
func listenAddress(mode string) (string, error) {
	switch mode {
	case "", "loopback":
		return "127.0.0.1:18082", nil
	case "container":
		return "0.0.0.0:18082", nil
	default:
		return "", errors.New("unsupported bind mode")
	}
}

// The command always probes a fixed loopback URL in main. It requires no
// database credentials or shell tools and never follows a redirect.
func probeReady(url string) error {
	transport := &http.Transport{Proxy: nil, DisableKeepAlives: true, ResponseHeaderTimeout: time.Second}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get(url)
	if err != nil {
		return errors.New("readiness unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New("readiness unavailable")
	}
	return nil
}
