package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A server asked too much (429) or failing is asked again, as long as it
// says up to a limit; another refusal is final.
func TestRequestAsksAgain(t *testing.T) {
	oldFailure, oldBusy, oldMax := failureWaits, busyWaits, maxRetryAfter
	failureWaits, busyWaits, maxRetryAfter = []time.Duration{0, 0}, []time.Duration{0, 0, 0}, 50*time.Millisecond
	defer func() { failureWaits, busyWaits, maxRetryAfter = oldFailure, oldBusy, oldMax }()
	for _, tc := range []struct {
		name       string
		statuses   []int // then 200
		retryAfter string
		ok         bool
		requests   int
	}{
		{"busy", []int{429, 429, 429}, "", true, 4},
		{"always busy", []int{429, 429, 429, 429, 429}, "", false, 4},
		{"busy, says for how long", []int{429}, "3600", true, 2},
		{"failing", []int{503, 502}, "", true, 3},
		{"always failing", []int{503, 503, 503, 503}, "", false, 3},
		{"busy then failing", []int{429, 503, 429}, "", true, 4},
		{"not found", []int{404}, "", false, 1},
	} {
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n++
			if n <= len(tc.statuses) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(tc.statuses[n-1])
			}
		}))
		start := time.Now()
		_, err := (&httpFetcher{client: srv.Client()}).get(context.Background(), srv.URL)
		srv.Close()
		if (err == nil) != tc.ok || n != tc.requests {
			t.Errorf("%s: %v after %d requests, want ok %v after %d", tc.name, err, n, tc.ok, tc.requests)
		}
		if tc.retryAfter != "" && time.Since(start) < maxRetryAfter {
			t.Errorf("%s: asked again after %s, before what the server said", tc.name, time.Since(start))
		}
	}
}
