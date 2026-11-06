// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// slowThenFast holds the first `slow` requests for `hold`, then answers 200 at once. The release
// channel lets the test end the held handlers when it is done, so the server closes promptly.
func slowThenFast(calls *int32, slow int32, hold time.Duration, release <-chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(calls, 1) <= slow {
			select {
			case <-time.After(hold):
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
}

// What http.Client really returns when its own Timeout fires, not a stand-in: a *url.Error that
// matches context.DeadlineExceeded and reports Timeout. It must classify as transient.
func TestIsTransientNetErr_realClientTimeout(t *testing.T) {
	release := make(chan struct{})
	var calls int32
	srv := httptest.NewServer(slowThenFast(&calls, 1, 5*time.Second, release))
	defer srv.Close()
	defer close(release)

	res, err := (&http.Client{Timeout: 50 * time.Millisecond}).Get(srv.URL)
	if res != nil {
		_ = res.Body.Close()
	}
	if err == nil {
		t.Fatal("want the client's timeout error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("this Go's client timeout no longer matches DeadlineExceeded, recheck the classifier: %v", err)
	}
	if !isTransientNetErr(err) {
		t.Errorf("a real http.Client timeout is not transient: %v", err)
	}
}

// A read the service holds past the per-attempt Timeout is sent again, and the retry's answer is
// returned.
func TestDo_retriesItsOwnPerAttemptTimeout(t *testing.T) {
	release := make(chan struct{})
	var calls int32
	srv := httptest.NewServer(slowThenFast(&calls, 1, 5*time.Second, release))
	defer srv.Close()
	defer close(release)

	c, waits := testClient(t, srv)
	c.http.Timeout = 50 * time.Millisecond
	res, err := c.Do(context.Background(), "GET", "/sdk/flows/f", nil)
	if err != nil {
		t.Fatalf("err = %v, want the retry's 200", err)
	}
	if res.Status != http.StatusOK {
		t.Fatalf("status = %d", res.Status)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("%d requests, want 2", got)
	}
	if len(*waits) != 1 {
		t.Errorf("waits = %v, want one backoff", *waits)
	}
}

// A POST is still never replayed, a timed-out one included: the service may have acted on it.
func TestDo_doesNotRetryPOSTAfterItsOwnTimeout(t *testing.T) {
	release := make(chan struct{})
	var calls int32
	srv := httptest.NewServer(slowThenFast(&calls, 1, 5*time.Second, release))
	defer srv.Close()
	defer close(release)

	c, _ := testClient(t, srv)
	c.http.Timeout = 50 * time.Millisecond
	if _, err := c.Do(context.Background(), "POST", "/sdk/flows", map[string]any{"flowId": "f"}); err == nil {
		t.Fatal("want the timeout error")
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("%d requests, want 1", got)
	}
}

// The caller's own deadline ends the request and is not retried, even though it also matches
// DeadlineExceeded: Terraform is giving up on the operation.
func TestDo_doesNotRetryWhenTheCallersDeadlinePasses(t *testing.T) {
	release := make(chan struct{})
	var calls int32
	srv := httptest.NewServer(slowThenFast(&calls, 100, 5*time.Second, release))
	defer srv.Close()
	defer close(release)

	c, waits := testClient(t, srv) // per-attempt Timeout stays at the 60-second default
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := c.Do(ctx, "GET", "/sdk/flows/f", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the caller's deadline", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("%d requests, want 1", got)
	}
	if len(*waits) != 0 {
		t.Errorf("slept %v after the caller's deadline", *waits)
	}
}
