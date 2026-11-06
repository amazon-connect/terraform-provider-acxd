// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflogtest"
)

// The API token must not reach a log line, an error string, or a request body.
//
// This closes a gap the threat model could otherwise only assert by inspection. "I read the code and
// the token is only ever set as a header" is true today and says nothing about tomorrow: the client
// logs request metadata on four paths (trace on send, debug on retry, failure and response), and any
// of them could grow a field that happens to carry it.
//
// The token is deliberately distinctive so a match cannot be a coincidence, and long enough that a
// truncated or partially-redacted leak still trips the check.
const leakCanaryToken = "acxd_live_CANARY_c4n4ry_MUST_NEVER_APPEAR_IN_OUTPUT_0123456789"

// captureLogs runs f with a tflog sink writing into a buffer, and returns everything logged.
func captureLogs(t *testing.T, f func(ctx context.Context)) string {
	t.Helper()
	var buf bytes.Buffer
	ctx := tflogtest.RootLogger(context.Background(), &buf)
	f(ctx)
	return buf.String()
}

// leakClient points a client with the canary token at a handler, at TRACE so every log path fires.
func leakClient(t *testing.T, h http.Handler) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(Config{
		Endpoint:    srv.URL,
		APIToken:    leakCanaryToken,
		WorkspaceID: "ws-canary",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// No sleeping in tests; the retry paths still have to be exercised, because a retry logs.
	c.wait = func(context.Context, time.Duration) error { return nil }
	return c
}

func assertNoLeak(t *testing.T, what, s string) {
	t.Helper()
	if strings.Contains(s, leakCanaryToken) {
		t.Errorf("THE API TOKEN LEAKED INTO %s.\n"+
			"A credential in provider output reaches CI logs, terminal scrollback and bug reports, "+
			"and an ACXD token does not expire — a leak has to be rotated, not waited out.\n\nContent:\n%s",
			what, s)
	}
	// A partial leak is still a leak: catch a prefix long enough to be unmistakable.
	if frag := leakCanaryToken[:24]; strings.Contains(s, frag) {
		t.Errorf("a FRAGMENT of the API token (%q) appears in %s", frag, what)
	}
}

// A successful request logs on the trace and response paths.
func TestTokenNeverLogged_Success(t *testing.T) {
	out := captureLogs(t, func(ctx context.Context) {
		c := leakClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		if _, err := c.Do(ctx, "GET", "/sdk/team", nil); err != nil {
			t.Fatalf("request failed: %v", err)
		}
	})
	if out == "" {
		t.Fatal("captured no log output at all, so this test proves nothing — the sink is not wired up")
	}
	assertNoLeak(t, "logs (success path)", out)
}

// A rejected credential is the dangerous case: the natural way to write that diagnostic is to
// include what was sent.
func TestTokenNeverLogged_Unauthorized(t *testing.T) {
	var err error
	out := captureLogs(t, func(ctx context.Context) {
		c := leakClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Unauthorized"}`))
		}))
		_, err = c.Do(ctx, "GET", "/sdk/team", nil)
	})
	if err == nil {
		t.Fatal("expected the 401 to surface as an error")
	}
	assertNoLeak(t, "logs (401 path)", out)
	assertNoLeak(t, "the returned error", err.Error())
}

// Retries log on their own path, and a 5xx exercises it.
func TestTokenNeverLogged_RetryAndServerError(t *testing.T) {
	var err error
	out := captureLogs(t, func(ctx context.Context) {
		c := leakClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"message":"try later"}`))
		}))
		_, err = c.Do(ctx, "GET", "/sdk/flows", nil)
	})
	if err == nil {
		t.Fatal("expected repeated 503s to surface as an error")
	}
	assertNoLeak(t, "logs (retry path)", out)
	assertNoLeak(t, "the returned error", err.Error())
}

// The token belongs in exactly one place: the x-api-key header. Never a query parameter (which lands
// in access logs), never the body.
func TestTokenOnlyInHeader(t *testing.T) {
	var sawHeader bool
	var query, body string
	c := leakClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawHeader = r.Header.Get("x-api-key") == leakCanaryToken
		query = r.URL.RawQuery
		b := make([]byte, 4096)
		n, _ := r.Body.Read(b)
		body = string(b[:n])
		_, _ = w.Write([]byte(`{}`))
	}))
	if _, err := c.Do(context.Background(), "POST", "/sdk/flows", map[string]any{"name": "x"}); err != nil {
		t.Fatalf("request failed: %v", err)
	}
	if !sawHeader {
		t.Error("the token did not arrive in x-api-key, so this test is not exercising the real path")
	}
	assertNoLeak(t, "the query string", query)
	assertNoLeak(t, "the request body", body)
}
