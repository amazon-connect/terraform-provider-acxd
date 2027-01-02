// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

// testClient points a Client at srv and replaces the backoff sleep with a
// recorder, so retry policy is asserted without real waiting.
func testClient(t *testing.T, srv *httptest.Server) (*Client, *[]time.Duration) {
	t.Helper()
	c, err := New(Config{Endpoint: srv.URL, APIToken: testToken, WorkspaceID: "ws-1"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var waits []time.Duration
	c.wait = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	return c, &waits
}

// Short on purpose: long enough to be a plausible header value, too short to match the
// `acxd_live_[A-Za-z0-9_-]{20,}` secret-detection rule. A fixture should not have to be
// allowlisted — every allowlist entry is a hole in the rule that protects real tokens.
const testToken = "acxd_live_FIXTURE"

// countingHandler serves the given statuses in order, repeating the last one.
func countingHandler(calls *int32, statuses ...int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n := int(atomic.AddInt32(calls, 1))
		st := statuses[len(statuses)-1]
		if n <= len(statuses) {
			st = statuses[n-1]
		}
		w.WriteHeader(st)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
}

func TestDo_retriesThenSucceedsOn503(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(countingHandler(&calls, 503, 503, 200))
	defer srv.Close()

	c, waits := testClient(t, srv)
	res, err := c.Do(context.Background(), "GET", "/sdk/flows", nil)
	if err != nil {
		t.Fatalf("expected eventual success, got %v", err)
	}
	if res.Status != 200 {
		t.Fatalf("status = %d, want 200", res.Status)
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("server saw %d calls, want 3", got)
	}
	if len(*waits) != 2 {
		t.Fatalf("backoffs = %v, want 2", *waits)
	}
	// Exponential: the second wait must exceed the first jitter floor, and both
	// stay under the per-retry ceiling.
	for i, d := range *waits {
		if d <= 0 || d > maxBackoff {
			t.Fatalf("backoff[%d] = %v, outside (0, %v]", i, d, maxBackoff)
		}
	}
}

// The SDK's POST /sdk/applications returns 500 on a SUCCESSFUL create; replaying
// it creates duplicate resources, so POST must never be retried at this layer.
func TestDo_doesNotRetryPOSTOn5xx(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(countingHandler(&calls, 500, 200))
	defer srv.Close()

	c, waits := testClient(t, srv)
	res, err := c.Do(context.Background(), "POST", "/sdk/applications", map[string]any{"name": "x"})
	if err == nil {
		t.Fatal("expected the 500 to surface as an error")
	}
	if res == nil || res.Status != 500 {
		t.Fatalf("res = %#v, want a populated Response with Status 500", res)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("POST was retried: server saw %d calls, want 1", got)
	}
	if len(*waits) != 0 {
		t.Fatalf("POST slept for backoff: %v", *waits)
	}
}

func TestDo_doesNotRetryPOSTOnNetworkError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	var attempts int32
	c, _ := testClient(t, srv)
	c.http.Transport = errTransport(&attempts, syscall.ECONNREFUSED)
	if _, err := c.Do(context.Background(), "POST", "/sdk/applications", map[string]any{}); err == nil {
		t.Fatal("expected network error")
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Fatalf("POST retried on network error: %d attempts", got)
	}
}

// A throttled request was never carried out, so a create or update is sent again like a read is.
func TestDo_retriesWritesOn429(t *testing.T) {
	for _, method := range []string{"POST", "PATCH"} {
		var calls int32
		srv := httptest.NewServer(countingHandler(&calls, 429, 429, 200))
		c, waits := testClient(t, srv)
		if _, err := c.Do(context.Background(), method, "/sdk/applications", map[string]any{}); err != nil {
			t.Errorf("%s: expected eventual success, got %v", method, err)
		}
		if got := atomic.LoadInt32(&calls); got != 3 {
			t.Errorf("%s: server saw %d calls, want 3", method, got)
		}
		for _, d := range *waits {
			if d < throttleBackoff/2 {
				t.Errorf("%s: waited %v after a 429, want at least %v", method, d, throttleBackoff/2)
			}
		}
		srv.Close()
	}
}

// conflictHandler answers the first n requests with a 409 carrying msg, then 200.
func conflictHandler(calls *int32, n int32, msg string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(calls, 1) <= n {
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprintf(w, `{"__type":"ConflictException","message":%q}`, msg)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
}

const concurrentMsg = "The item was modified concurrently; please retry."

// The service refused the write and stored nothing, so every method is replayed, POST and PATCH too.
func TestDo_retriesModifiedConcurrentlyForEveryMethod(t *testing.T) {
	for _, method := range []string{"POST", "PATCH", "PUT", "DELETE"} {
		t.Run(method, func(t *testing.T) {
			var calls int32
			srv := httptest.NewServer(conflictHandler(&calls, maxConflictAttempts-1, concurrentMsg))
			defer srv.Close()
			c, waits := testClient(t, srv)
			if _, err := c.Do(context.Background(), method, "/sdk/modalities", map[string]any{"a": 1}); err != nil {
				t.Fatalf("expected eventual success, got %v", err)
			}
			if got := atomic.LoadInt32(&calls); got != maxConflictAttempts {
				t.Errorf("server saw %d calls, want %d", got, maxConflictAttempts)
			}
			if len(*waits) != maxConflictAttempts-1 {
				t.Errorf("waits = %v, want one before each retry", *waits)
			}
		})
	}
}

func TestDo_givesUpOnModifiedConcurrently(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(conflictHandler(&calls, 1000, concurrentMsg))
	defer srv.Close()
	c, _ := testClient(t, srv)
	res, err := c.Do(context.Background(), "POST", "/sdk/modalities", map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "modified concurrently") {
		t.Fatalf("err = %v, want the service's own 409", err)
	}
	if res == nil || res.Status != http.StatusConflict {
		t.Fatalf("res = %#v, want the 409", res)
	}
	if got := atomic.LoadInt32(&calls); got != maxConflictAttempts {
		t.Errorf("server saw %d calls, want %d", got, maxConflictAttempts)
	}
}

// Any other 409 is an answer, not a collision: an id that is held stays held.
func TestDo_doesNotRetryOther409s(t *testing.T) {
	for _, method := range []string{"POST", "PATCH", "DELETE", "GET"} {
		var calls int32
		srv := httptest.NewServer(conflictHandler(&calls, 1, "Modality already exists"))
		c, _ := testClient(t, srv)
		if _, err := c.Do(context.Background(), method, "/sdk/modalities", nil); err == nil {
			t.Errorf("%s: expected the 409", method)
		}
		if got := atomic.LoadInt32(&calls); got != 1 {
			t.Errorf("%s: server saw %d calls, want 1", method, got)
		}
		srv.Close()
	}
}

// A POST that is refused and then gets a 5xx stops there: only the refusal proves nothing was stored.
func TestDo_stopsOn5xxAfterModifiedConcurrently(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprintf(w, `{"message":%q}`, concurrentMsg)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	c, _ := testClient(t, srv)
	if res, err := c.Do(context.Background(), "POST", "/sdk/applications", nil); err == nil || res.Status != 500 {
		t.Fatalf("res = %#v, err = %v, want the 500", res, err)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("server saw %d calls, want 2", got)
	}
}

func TestDoOnce(t *testing.T) {
	for _, h := range []func(*int32) http.HandlerFunc{
		func(n *int32) http.HandlerFunc { return conflictHandler(n, 1, concurrentMsg) },
		func(n *int32) http.HandlerFunc { return countingHandler(n, 429, 200) },
		func(n *int32) http.HandlerFunc { return countingHandler(n, 503, 200) },
	} {
		var calls int32
		srv := httptest.NewServer(h(&calls))
		c, _ := testClient(t, srv)
		if res, err := c.DoOnce(context.Background(), "DELETE", "/sdk/flows/x", nil); err == nil || res == nil {
			t.Errorf("res = %#v, err = %v, want the first answer", res, err)
		}
		if got := atomic.LoadInt32(&calls); got != 1 {
			t.Errorf("server saw %d calls, want 1", got)
		}
		srv.Close()
	}
}

func TestDo_honorsRetryAfterSeconds(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(func(calls *int32) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if atomic.AddInt32(calls, 1) == 1 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(429)
				return
			}
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{}`))
		}
	}(&calls))
	defer srv.Close()

	c, waits := testClient(t, srv)
	if _, err := c.Do(context.Background(), "GET", "/sdk/flows", nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(*waits) != 1 {
		t.Fatalf("waits = %v, want exactly 1", *waits)
	}
	// Retry-After wins over exponential backoff, verbatim and un-jittered.
	if (*waits)[0] != 2*time.Second {
		t.Fatalf("wait = %v, want 2s from Retry-After", (*waits)[0])
	}
}

func TestDo_clampsAbsurdRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "86400")
		w.WriteHeader(503)
	}))
	defer srv.Close()

	c, waits := testClient(t, srv)
	if _, err := c.Do(context.Background(), "GET", "/sdk/flows", nil); err == nil {
		t.Fatal("expected error after exhausting retries")
	}
	var total time.Duration
	for _, d := range *waits {
		if d > maxRetryAfter {
			t.Fatalf("Retry-After not clamped: %v", d)
		}
		total += d
	}
	if total > maxTotalWait {
		t.Fatalf("total wait %v exceeds budget %v", total, maxTotalWait)
	}
	// A clamped Retry-After must still leave room for every allowed retry —
	// otherwise a hostile header silently degrades the policy to zero retries.
	if len(*waits) != maxAttempts-1 {
		t.Fatalf("clamped Retry-After cost us retries: %d backoffs, want %d", len(*waits), maxAttempts-1)
	}
}

func TestDo_honorsRetryAfterHTTPDate(t *testing.T) {
	res := &Response{Status: 503, header: http.Header{
		"Retry-After": []string{time.Now().Add(3 * time.Second).UTC().Format(http.TimeFormat)},
	}}
	d, ok := retryAfter(res)
	if !ok {
		t.Fatal("HTTP-date Retry-After not parsed")
	}
	if d < 1*time.Second || d > 4*time.Second {
		t.Fatalf("parsed delay = %v, want ~3s", d)
	}
}

func TestRetryAfter_ignoresGarbageAndMissing(t *testing.T) {
	for name, res := range map[string]*Response{
		"nil":     nil,
		"no hdr":  {Status: 503, header: http.Header{}},
		"garbage": {Status: 503, header: http.Header{"Retry-After": []string{"soon-ish"}}},
	} {
		if _, ok := retryAfter(res); ok {
			t.Errorf("%s: expected no Retry-After", name)
		}
	}
	// A date in the past must floor at zero rather than go negative.
	past := &Response{Status: 503, header: http.Header{
		"Retry-After": []string{time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)},
	}}
	if d, ok := retryAfter(past); !ok || d != 0 {
		t.Fatalf("past date → (%v, %v), want (0, true)", d, ok)
	}
}

// The exported accessor is the same parse and the same clamp, so a caller retrying a POST honors
// the header exactly as Do does for a GET.
func TestResponseRetryAfter_isTheRetryLoopsValue(t *testing.T) {
	for name, tc := range map[string]struct {
		res    *Response
		want   time.Duration
		wantOK bool
	}{
		"seconds": {&Response{Status: 429, header: http.Header{"Retry-After": []string{"2"}}}, 2 * time.Second, true},
		"clamped": {&Response{Status: 429, header: http.Header{"Retry-After": []string{"86400"}}}, maxRetryAfter, true},
		"absent":  {&Response{Status: 429, header: http.Header{}}, 0, false},
		"nil":     {nil, 0, false},
	} {
		if d, ok := tc.res.RetryAfter(); d != tc.want || ok != tc.wantOK {
			t.Errorf("%s: RetryAfter() = (%v, %v), want (%v, %v)", name, d, ok, tc.want, tc.wantOK)
		}
	}
}

func TestDo_returnsImmediatelyOnNonRetryable400(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(countingHandler(&calls, 400, 200))
	defer srv.Close()

	c, waits := testClient(t, srv)
	res, err := c.Do(context.Background(), "GET", "/sdk/flows/bogus", nil)
	if err == nil {
		t.Fatal("expected a 400 to be an error")
	}
	if res == nil || res.Status != 400 {
		t.Fatalf("res = %#v, want Status 400", res)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("400 was retried: %d calls", got)
	}
	if len(*waits) != 0 {
		t.Fatalf("slept on a 400: %v", *waits)
	}
	// The error text must still carry the status so resource code can match on it.
	if !strings.Contains(err.Error(), "400") {
		t.Fatalf("error lost the status: %v", err)
	}
}

func TestDo_capsAttempts(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(countingHandler(&calls, 503))
	defer srv.Close()

	c, _ := testClient(t, srv)
	if _, err := c.Do(context.Background(), "DELETE", "/sdk/flows/x", nil); err == nil {
		t.Fatal("expected error after exhausting retries")
	}
	if got := int(atomic.LoadInt32(&calls)); got != maxAttempts {
		t.Fatalf("server saw %d calls, want maxAttempts=%d", got, maxAttempts)
	}
}

// errTransport fails every round trip with err, counting attempts.
func errTransport(n *int32, err error) http.RoundTripper {
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(n, 1)
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: err}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDo_retriesTransientNetworkErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	var attempts int32
	c, _ := testClient(t, srv)
	c.http.Transport = errTransport(&attempts, syscall.ECONNREFUSED)

	res, err := c.Do(context.Background(), "GET", "/sdk/flows", nil)
	if err == nil {
		t.Fatal("expected the network error to surface")
	}
	if res != nil {
		t.Fatalf("res should be nil on a transport error, got %#v", res)
	}
	if got := int(atomic.LoadInt32(&attempts)); got != maxAttempts {
		t.Fatalf("attempts = %d, want maxAttempts=%d", got, maxAttempts)
	}
}

func TestIsTransientNetErr_classification(t *testing.T) {
	wrap := func(e error) error { // how http.Client actually surfaces errors
		return &url.Error{Op: "Get", URL: "https://x.test", Err: &net.OpError{Op: "dial", Err: e}}
	}
	transient := map[string]error{
		"conn refused":   wrap(syscall.ECONNREFUSED),
		"conn reset":     wrap(syscall.ECONNRESET),
		"broken pipe":    wrap(syscall.EPIPE),
		"host unreach":   wrap(syscall.EHOSTUNREACH),
		"timed out":      wrap(syscall.ETIMEDOUT),
		"unexpected eof": wrap(io.ErrUnexpectedEOF),
		"temp dns":       &url.Error{Op: "Get", Err: &net.DNSError{Err: "server misbehaving", IsTemporary: true}},
		"client timeout": &url.Error{Op: "Get", Err: timeoutErr{}},
	}
	for name, err := range transient {
		if !isTransientNetErr(err) {
			t.Errorf("%s: want transient, got not", name)
		}
	}

	notTransient := map[string]error{
		"context canceled":   context.Canceled,
		"deadline exceeded":  context.DeadlineExceeded,
		"nil":                nil,
		"plain error":        fmt.Errorf("json: cannot unmarshal"),
		"permanent dns":      &url.Error{Op: "Get", Err: &net.DNSError{Err: "no such host", IsNotFound: true}},
		"bad tls / url.Err":  &url.Error{Op: "Get", Err: fmt.Errorf("x509: certificate signed by unknown authority")},
		"unsupported scheme": &url.Error{Op: "Get", Err: fmt.Errorf("unsupported protocol scheme \"ftp\"")},
	}
	for name, err := range notTransient {
		if isTransientNetErr(err) {
			t.Errorf("%s: want NOT transient, got transient", name)
		}
	}
}

// timeoutErr is a net.Error that reports a timeout (what http.Client returns when
// its own Timeout fires).
type timeoutErr struct{}

func (timeoutErr) Error() string   { return "timeout awaiting response headers" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// A permanently-broken request must fail fast rather than burn the retry budget.
func TestDo_doesNotRetryPermanentTransportError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	var attempts int32
	c, waits := testClient(t, srv)
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		atomic.AddInt32(&attempts, 1)
		return nil, fmt.Errorf("x509: certificate signed by unknown authority")
	})
	if _, err := c.Do(context.Background(), "GET", "/sdk/flows", nil); err == nil {
		t.Fatal("expected the TLS error to surface")
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Fatalf("retried a permanent TLS failure: %d attempts", got)
	}
	if len(*waits) != 0 {
		t.Fatalf("slept on a permanent failure: %v", *waits)
	}
}

func TestDo_stopsRetryingWhenContextIsCancelled(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(countingHandler(&calls, 503))
	defer srv.Close()

	c, _ := New(Config{Endpoint: srv.URL, APIToken: testToken, WorkspaceID: "ws-1"})
	ctx, cancel := context.WithCancel(context.Background())
	c.wait = func(context.Context, time.Duration) error {
		cancel() // simulate the operation being canceled during backoff
		return context.Canceled
	}
	if _, err := c.Do(ctx, "GET", "/sdk/flows", nil); err == nil {
		t.Fatal("expected the last 503 error to surface")
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("kept going after cancellation: %d calls", got)
	}
	_ = ctx
}

func TestBackoff_isExponentialWithJitterAndCapped(t *testing.T) {
	for attempt := 1; attempt <= 8; attempt++ {
		ceiling := initialBackoff << (attempt - 1)
		if ceiling > maxBackoff || ceiling <= 0 {
			ceiling = maxBackoff
		}
		for i := 0; i < 50; i++ {
			d := backoff(attempt, nil)
			if d < ceiling/10 || d > ceiling {
				t.Fatalf("attempt %d: backoff %v outside [%v, %v]", attempt, d, ceiling/10, ceiling)
			}
		}
	}
}

func TestBackoff_jitterVaries(t *testing.T) {
	seen := map[time.Duration]bool{}
	for i := 0; i < 100; i++ {
		seen[backoff(2, nil)] = true
	}
	if len(seen) < 5 {
		t.Fatalf("backoff looks unjittered: only %d distinct values", len(seen))
	}
}

func TestIsIdempotent(t *testing.T) {
	for m, want := range map[string]bool{
		"GET": true, "get": true, "HEAD": true, "PUT": true, "DELETE": true, "OPTIONS": true,
		"POST": false, "post": false, "PATCH": false,
	} {
		if got := isIdempotent(m); got != want {
			t.Errorf("isIdempotent(%q) = %v, want %v", m, got, want)
		}
	}
}

// --- logging hygiene ---------------------------------------------------------

func TestDo_neverLogsTokenHeadersOrBodies(t *testing.T) {
	var calls int32
	secretInResponse := `{"webhookSecret":"RESP_SHARED_SECRET_9f2"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write([]byte(secretInResponse))
	}))
	defer srv.Close()

	var buf bytes.Buffer
	ctx := tflogtest.RootLogger(context.Background(), &buf)

	c, _ := testClient(t, srv)
	if _, err := c.Do(ctx, "PUT", "/sdk/data-requests/dr-1", map[string]any{
		"webhookSharedSecret": "REQ_SHARED_SECRET_abc",
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	logs := buf.String()
	if logs == "" {
		t.Fatal("no log output captured — the logging assertions would be vacuous")
	}
	for _, forbidden := range []string{
		testToken,               // api token
		"x-api-key",             // header name (and thus any chance of its value)
		"REQ_SHARED_SECRET_abc", // request body secret
		"RESP_SHARED_SECRET_9f2",
		"webhookSharedSecret",
	} {
		if strings.Contains(logs, forbidden) {
			t.Errorf("log output leaked %q:\n%s", forbidden, logs)
		}
	}
	// ...while the operability metadata IS present.
	for _, want := range []string{"PUT", "/sdk/data-requests/dr-1", "attempt", "duration_ms", "status"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log output missing %q:\n%s", want, logs)
		}
	}
}

// --- User-Agent + timeout ----------------------------------------------------

func TestDo_sendsUserAgentAndAuthHeaders(t *testing.T) {
	var gotUA, gotKey, gotWS string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA, gotKey, gotWS = r.Header.Get("User-Agent"), r.Header.Get("x-api-key"), r.Header.Get("x-workspace-id")
		w.WriteHeader(200)
	}))
	defer srv.Close()

	c, err := New(Config{Endpoint: srv.URL, APIToken: testToken, WorkspaceID: "ws-9", Version: "1.2.3"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.Do(context.Background(), "GET", "/sdk/flows", nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.HasPrefix(gotUA, userAgentProduct+"/1.2.3") {
		t.Fatalf("User-Agent = %q, want %s/1.2.3 prefix", gotUA, userAgentProduct)
	}
	if gotKey != testToken || gotWS != "ws-9" {
		t.Fatalf("auth headers not preserved: key=%q ws=%q", gotKey, gotWS)
	}
}

func TestNew_userAgentAndTimeoutDefaults(t *testing.T) {
	c, err := New(Config{Region: "ca-central-1", APIToken: "t", WorkspaceID: "w"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.http.Timeout != DefaultTimeout {
		t.Fatalf("timeout = %v, want default %v", c.http.Timeout, DefaultTimeout)
	}
	if !strings.HasPrefix(c.userAgent, userAgentProduct+"/"+defaultVersion) {
		t.Fatalf("default User-Agent = %q", c.userAgent)
	}
}

func TestNew_timeoutOverride(t *testing.T) {
	c, err := New(Config{Region: "ca-central-1", APIToken: "t", WorkspaceID: "w", Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.http.Timeout != 5*time.Second {
		t.Fatalf("timeout = %v, want 5s", c.http.Timeout)
	}
}

// A live apply must never hang unboundedly, and the constants must be mutually
// consistent: neither exponential backoff nor a clamped Retry-After may exhaust
// the total-wait budget before maxAttempts is reached, or the budget check would
// silently cancel retries the policy claims to allow.
func TestRetryPolicy_constantsAreSelfConsistent(t *testing.T) {
	var expWorst time.Duration
	for attempt := 1; attempt < maxAttempts; attempt++ {
		d := initialBackoff << (attempt - 1)
		if d > maxBackoff {
			d = maxBackoff
		}
		expWorst += d
	}
	if expWorst > maxTotalWait {
		t.Errorf("worst-case exponential backoff %v exceeds maxTotalWait %v", expWorst, maxTotalWait)
	}
	if ra := maxRetryAfter * time.Duration(maxAttempts-1); ra > maxTotalWait {
		t.Errorf("worst-case clamped Retry-After total %v exceeds maxTotalWait %v", ra, maxTotalWait)
	}
	var conflictWorst time.Duration
	for attempt := 1; attempt < maxConflictAttempts; attempt++ {
		conflictWorst += min(initialBackoff<<(attempt-1), maxBackoff)
	}
	if conflictWorst > maxTotalWait {
		t.Errorf("worst-case 409 backoff %v exceeds maxTotalWait %v", conflictWorst, maxTotalWait)
	}
	var throttleWorst time.Duration
	for attempt := 1; attempt < maxAttempts; attempt++ {
		d := throttleBackoff << (attempt - 1)
		if d > maxBackoff {
			d = maxBackoff
		}
		throttleWorst += d
	}
	if throttleWorst > maxTotalWait {
		t.Errorf("worst-case 429 backoff %v exceeds maxTotalWait %v", throttleWorst, maxTotalWait)
	}
}
