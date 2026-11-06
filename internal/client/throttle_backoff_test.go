// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A 429 without Retry-After waits at least half of throttleBackoff × 2^(attempt-1), capped, so the
// three retries span 5.5 to 11 seconds; a 503 keeps the short full-jitter backoff.
func TestBackoff_throttleWaitsLongerThanABlip(t *testing.T) {
	throttled := &Response{Status: http.StatusTooManyRequests}
	var lo, hi time.Duration
	for attempt := 1; attempt < maxAttempts; attempt++ {
		ceiling := throttleBackoff << (attempt - 1)
		if ceiling > maxBackoff {
			ceiling = maxBackoff
		}
		lo, hi = lo+ceiling/2, hi+ceiling
		seen := map[time.Duration]bool{}
		for i := 0; i < 200; i++ {
			d := backoff(attempt, throttled)
			if d < ceiling/2 || d > ceiling {
				t.Fatalf("attempt %d: 429 backoff %v outside [%v, %v]", attempt, d, ceiling/2, ceiling)
			}
			seen[d] = true
		}
		if len(seen) < 5 {
			t.Errorf("attempt %d: 429 backoff looks unjittered: %d distinct values", attempt, len(seen))
		}
	}
	if lo != 5500*time.Millisecond || hi != 11*time.Second {
		t.Errorf("429 retries span %v to %v, want 5.5s to 11s", lo, hi)
	}
	for i := 0; i < 50; i++ {
		if d := backoff(1, &Response{Status: http.StatusServiceUnavailable}); d > initialBackoff {
			t.Fatalf("503 backoff %v exceeds initialBackoff %v", d, initialBackoff)
		}
	}
}

// Through Do: three 429s then a 200 is retried with the longer waits.
func TestDo_throttledReadUsesTheLongerBackoff(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(countingHandler(&calls, 429, 429, 429, 200))
	defer srv.Close()
	c, waits := testClient(t, srv)
	if _, err := c.Do(context.Background(), "GET", "/sdk/flows/f", nil); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(*waits) != 3 {
		t.Fatalf("waits = %v, want 3", *waits)
	}
	var total time.Duration
	for _, w := range *waits {
		total += w
	}
	if total < 5500*time.Millisecond {
		t.Errorf("429 waits total %v, want at least 5.5s", total)
	}
}
