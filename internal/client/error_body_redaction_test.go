// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// An error response is quoted in the error message, which reaches terminals and CI logs. Fields named
// like a credential are redacted first, at any depth; the service's own explanation is kept. Found by
// the CSE security scan.
func TestErrorBodyRedactsCredentialFields(t *testing.T) {
	const secret, key, header = "zz-secret-value-canary", "zz-api-key-canary", "zz-header-canary"
	c := leakClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"value is not valid","value":"` + secret +
			`","detail":{"apiKey":"` + key + `","headers":[{"key":"x-shared-secret","value":"` + header + `"}]}}`))
	}))
	_, err := c.Do(context.Background(), "POST", "/sdk/secrets", map[string]any{"name": "n"})
	if err == nil {
		t.Fatal("want an error for a 400")
	}
	msg := err.Error()
	for _, leaked := range []string{secret, key, header} {
		if strings.Contains(msg, leaked) {
			t.Errorf("the error message quotes a credential field's value %q:\n%s", leaked, msg)
		}
	}
	if !strings.Contains(msg, "value is not valid") || !strings.Contains(msg, "x-shared-secret") {
		t.Errorf("the error message lost the service's explanation:\n%s", msg)
	}
}

// A body that is not JSON, or JSON with nothing to redact, is quoted exactly as the service sent it.
func TestErrorBodyWithoutCredentialFieldsIsUnchanged(t *testing.T) {
	for _, body := range []string{`{"message":"Flow already exists"}`, `upstream request timeout`} {
		if got := redactErrorBody([]byte(body)); got != body {
			t.Errorf("redactErrorBody(%q) = %q, want it unchanged", body, got)
		}
	}
}
