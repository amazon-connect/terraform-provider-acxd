// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A redirect must never be followed. net/http copies the original request's headers to the
// redirect target, including custom ones such as x-api-key, even when the target is another host:
// across domains it strips only Authorization, WWW-Authenticate and Cookie. So following a 3xx from
// a misconfigured `endpoint`, a proxy or a captive portal would hand the API token to whatever host
// the Location header names. The SDK API never redirects, so a redirect is always an error.
func TestRedirectIsRefusedAndTokenNeverReachesTarget(t *testing.T) {
	// The allowlisted leak canary from credential_leak_test.go: token-shaped, so a leak is
	// unmistakable, and already known to the secret scanner, so this file adds no new exception.
	const token = leakCanaryToken

	var reached atomic.Int32
	var leaked atomic.Value
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		leaked.Store(r.Header.Get("x-api-key"))
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer target.Close()

	for _, code := range []int{
		http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.Path, code)
			}))
			defer origin.Close()

			c, err := New(Config{Endpoint: origin.URL, APIToken: token, WorkspaceID: "w"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Do(t.Context(), "GET", "/sdk/workspaces", nil)
			if err == nil {
				t.Fatalf("a %d redirect must be an error, got success", code)
			}
			if !strings.Contains(err.Error(), "redirect") {
				t.Errorf("error should say a redirect was refused; got: %v", err)
			}
			if strings.Contains(err.Error(), token) {
				t.Errorf("error message contains the token: %v", err)
			}
		})
	}

	if n := reached.Load(); n != 0 {
		t.Fatalf("the redirect target received %d request(s), and x-api-key %q with them", n, leaked.Load())
	}
}
