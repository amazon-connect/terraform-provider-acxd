// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Locks for how a DEGRADED read is classified and reported.
//
// Two defects motivate these. Every LIST-fallback read used to answer "Could not verify X"
// with no status and no body, so an expired token, a route that does not exist and a gateway
// 500 produced the same unactionable warning. And knowledge base documents, which have no
// GET-by-id route at all, collapsed EVERY error into "inconclusive, keep state" — so a
// rejected credential read as a healthy plan.
//
// The classifier is the risky half, and it is risky in one specific direction: analytics-tags
// and context-variables have no GET-by-id route either, so their 403 branch is the only read
// path they have. A classifier that inferred "auth" from an unrecognized 403 would hard-fail
// every plan touching them. That is why most of the table below is 403s that must NOT be
// treated as auth.

// degradedReadHandler answers every request with one status and body, which is how the
// gateway behaves in each failure mode under test.
func degradedReadHandler(status int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
}

func TestIsAuthDenialClassifiesOnPositiveSignalsOnly(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"401 is auth", http.StatusUnauthorized, `{"message":"Unauthorized"}`, true},
		{"401 with an empty body is still auth", http.StatusUnauthorized, "", true},
		// An unmatched route answers 403, never 401, so the status wins here.
		{"401 outranks the unmatched-route body", http.StatusUnauthorized,
			`{"message":"Missing Authentication Token"}`, true},

		// The negatives that matter: each of these must keep the LIST fallback, because for
		// several domains that fallback is the only read path there is.
		{"403 unmatched route keeps the fallback", http.StatusForbidden,
			`{"message":"Missing Authentication Token"}`, false},
		{"403 with an empty body keeps the fallback", http.StatusForbidden, "", false},
		{"403 with a WAF page keeps the fallback", http.StatusForbidden,
			"<html><body>Request blocked</body></html>", false},
		{"a bare Forbidden keeps the fallback", http.StatusForbidden, `{"message":"Forbidden"}`, false},
		{"AccessDeniedException keeps the fallback", http.StatusForbidden,
			`{"__type":"AccessDeniedException","message":"not allowed"}`, false},

		{"403 naming an invalid token is auth", http.StatusForbidden,
			`{"message":"The security token included in the request is invalid."}`, true},
		{"403 naming an expired token is auth", http.StatusForbidden,
			`{"__type":"ExpiredTokenException","message":"the credential has expired"}`, true},
		{"403 naming a rejected api key is auth", http.StatusForbidden, `{"message":"Invalid API key"}`, true},

		{"the 400 path-validator bug is not auth", http.StatusBadRequest,
			`{"__type":"ValidationException","message":"name is not in the expected format."}`, false},
		{"405 is not auth", http.StatusMethodNotAllowed, `{"message":"Method Not Allowed"}`, false},
		{"500 is not auth", http.StatusInternalServerError, `{"message":"boom"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := &client.Response{Status: tc.status, Raw: []byte(tc.body)}
			if got := isAuthDenial(res, nil); got != tc.want {
				t.Errorf("isAuthDenial(%d, %q) = %v, want %v", tc.status, tc.body, got, tc.want)
			}
		})
	}

	t.Run("a transport failure is not a verdict on the credential", func(t *testing.T) {
		if isAuthDenial(nil, errors.New("dial tcp: connection refused")) {
			t.Error("a connection failure was reported as an auth denial")
		}
	})
}

func TestListFindErrCarriesTheFailureIntoTheDiagnostic(t *testing.T) {
	const collection = "/sdk/analytics-tags"

	t.Run("a healthy listing carries the item and no failure", func(t *testing.T) {
		c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"name":"alpha","type":"positive"}]}`))
		}))
		lr := listFindErr(context.Background(), c, collection, "name", "alpha")
		if lr.found != existsYes {
			t.Fatalf("found = %v, want existsYes", lr.found)
		}
		if lr.item == nil {
			t.Fatal("item is nil: the caller cannot hydrate, so import returns a bare resource")
		}
		if lr.err != nil {
			t.Errorf("err = %v, want nil on a successful read", lr.err)
		}
	})

	t.Run("401 fails the read instead of degrading to a warning", func(t *testing.T) {
		c := newTestClient(t, degradedReadHandler(http.StatusUnauthorized, `{"message":"Unauthorized"}`))
		lr := listFindErr(context.Background(), c, collection, "name", "alpha")
		if lr.found != existsUnknown {
			t.Fatalf("found = %v, want existsUnknown", lr.found)
		}
		if !lr.authDenied() {
			t.Fatal("a 401 was not classified as an auth denial, so the read degrades to a " +
				"warning and the plan reports no changes for a resource it never read")
		}
		var d diag.Diagnostics
		authDenialError(&d, "analytics_tag alpha", lr.err)
		if d.ErrorsCount() != 1 {
			t.Fatalf("errors = %d, want 1", d.ErrorsCount())
		}
		detail := d.Errors()[0].Detail()
		for _, want := range []string{"401", "api_token"} {
			if !strings.Contains(detail, want) {
				t.Errorf("auth diagnostic omits %q, so it is not diagnosable: %s", want, detail)
			}
		}
	})

	t.Run("403 unmatched route keeps the fallback and warns with the body", func(t *testing.T) {
		const body = `{"message":"Missing Authentication Token"}`
		c := newTestClient(t, degradedReadHandler(http.StatusForbidden, body))
		lr := listFindErr(context.Background(), c, collection, "name", "alpha")
		if lr.found != existsUnknown {
			t.Fatalf("found = %v, want existsUnknown", lr.found)
		}
		if lr.authDenied() {
			t.Fatal("an unmatched route was misread as an auth denial: that hard-fails every " +
				"plan touching analytics-tags or context-variables, whose only read path this is")
		}
		var d diag.Diagnostics
		degradedReadWarning(&d, "analytics_tag alpha",
			errors.New(`GET /sdk/analytics-tags/alpha → 403: `+body), lr)
		if d.ErrorsCount() != 0 {
			t.Fatalf("errors = %d, want 0: an unreadable route must not fail the plan", d.ErrorsCount())
		}
		if d.WarningsCount() != 1 {
			t.Fatalf("warnings = %d, want 1", d.WarningsCount())
		}
		if got := d.Warnings()[0].Summary(); got != "Could not verify analytics_tag alpha" {
			t.Errorf("warning summary = %q", got)
		}
		detail := d.Warnings()[0].Detail()
		for _, want := range []string{"GET-by-id:", "LIST:", "403", "Missing Authentication Token"} {
			if !strings.Contains(detail, want) {
				t.Errorf("warning omits %q, so the two failures cannot be told apart: %s", want, detail)
			}
		}
	})

	t.Run("a 200 with no items array is inconclusive and says so", func(t *testing.T) {
		c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"unexpected":"shape"}`))
		}))
		lr := listFindErr(context.Background(), c, collection, "name", "alpha")
		if lr.found != existsUnknown {
			t.Fatalf("found = %v, want existsUnknown", lr.found)
		}
		if lr.err == nil {
			t.Fatal("err is nil: the warning would say only 'could not verify'")
		}
		if !strings.Contains(lr.why(), "items") {
			t.Errorf("failure text does not explain the shape problem: %s", lr.why())
		}
	})
}

// TestKBDocumentFindInListSeparatesAuthFromOutage covers the worst of the eight cases:
// knowledge base documents have no GET-by-id read at all, so this LIST is the whole read and
// every error used to collapse into "inconclusive, keep state".
func TestKBDocumentFindInListSeparatesAuthFromOutage(t *testing.T) {
	m := &kbDocumentModel{
		KnowledgeBaseID: types.StringValue("3f1c0000-0000-4000-8000-000000000000"),
		DocumentID:      types.StringValue("manuals/policy.pdf"),
	}

	t.Run("a 500 is inconclusive, never absent", func(t *testing.T) {
		r := &kbDocumentResource{c: newTestClient(t,
			degradedReadHandler(http.StatusInternalServerError, `{"message":"boom"}`))}
		lr := r.findInList(context.Background(), m)
		if lr.found == existsNo {
			t.Fatal("a 500 read as 'the document is gone': Read would drop a live registration " +
				"from state and the next apply would re-register it")
		}
		if lr.found != existsUnknown {
			t.Fatalf("found = %v, want existsUnknown", lr.found)
		}
		if lr.authDenied() {
			t.Error("a 500 was misclassified as an auth denial")
		}
		var d diag.Diagnostics
		degradedReadWarning(&d, "knowledge_base_document "+m.DocumentID.ValueString(), nil, lr)
		if d.WarningsCount() != 1 || d.ErrorsCount() != 0 {
			t.Fatalf("warnings = %d, errors = %d; want 1 and 0", d.WarningsCount(), d.ErrorsCount())
		}
		detail := d.Warnings()[0].Detail()
		if !strings.Contains(detail, "500") {
			t.Errorf("the warning does not carry the status: %s", detail)
		}
		if strings.Contains(detail, "GET-by-id") {
			t.Errorf("this domain has no GET-by-id, so the warning must not claim one failed: %s", detail)
		}
	})

	t.Run("a 401 fails the read", func(t *testing.T) {
		r := &kbDocumentResource{c: newTestClient(t,
			degradedReadHandler(http.StatusUnauthorized, `{"message":"Unauthorized"}`))}
		lr := r.findInList(context.Background(), m)
		if !lr.authDenied() {
			t.Fatal("a 401 on the only read this resource has was reported as inconclusive, " +
				"which leaves `plan -refresh-only` reporting no changes")
		}
	})

	t.Run("a healthy listing still finds and returns the document", func(t *testing.T) {
		r := &kbDocumentResource{c: newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"items":[
				{"documentId":"other.pdf","uploadStatus":"UPLOADED"},
				{"documentId":"manuals/policy.pdf","uploadStatus":"UPLOADED","contentType":"application/pdf"}
			]}`))
		}))}
		lr := r.findInList(context.Background(), m)
		if lr.found != existsYes {
			t.Fatalf("found = %v, want existsYes", lr.found)
		}
		if got, _ := lr.item["contentType"].(string); got != "application/pdf" {
			t.Errorf(`item["contentType"] = %q, want "application/pdf"`, got)
		}
	})
}
