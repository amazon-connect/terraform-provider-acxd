// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
)

// Coverage for the configure-time credential preflight, which had none — and shipped a
// regression because of it.
//
// WHAT WENT WRONG. The preflight was written to `AddError` when `GET /sdk/team` came back
// `401`, on the reasoning that nothing can work without a valid token. That reasoning is
// wrong, and the README's own quickstart is the counterexample: `terraform plan` from empty
// state issues no API call at all, so it had always worked with a dummy token — and the
// error made it fail. The same error broke `terraform validate` and any CI plan that runs
// without production secrets.
//
// Nothing caught it. The unit suite passed, the acceptance suite passed (it has real
// credentials, so the branch never fired), and the break only appeared when the quickstart
// in README.md was run by hand. Hence a test at the severity level rather than the message
// level: the message can be reworded freely, but the severity is a behavioral contract.

// preflightDiags runs the preflight against a stub gateway and returns what it reported.
func preflightDiags(t *testing.T, status int, body string) diag.Diagnostics {
	t.Helper()
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	var diags diag.Diagnostics
	preflight(context.Background(), c, "ca-central-1", &diags)
	return diags
}

// A refused credential must NEVER be an error, because Configure runs before Terraform knows
// whether any API call is needed.
func TestPreflightNeverBlocksConfigure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"unauthorized", 401, `{"message":"Unauthorized"}`},
		{"forbidden", 403, `{"message":"Missing Authentication Token"}`},
		{"server fault", 500, `{"message":"boom"}`},
		{"gateway timeout", 504, `{"message":"timeout"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diags := preflightDiags(t, tc.status, tc.body)
			if diags.HasError() {
				t.Fatalf("preflight produced an ERROR for %s, which blocks `terraform plan`, "+
					"`terraform validate`, and any CI plan without live credentials. A create-only "+
					"plan makes no API call, so a bad credential here is not yet a failure — warn, "+
					"do not block. Diagnostics: %v", tc.name, diags.Errors())
			}
		})
	}
}

// The warning still has to earn its place: on a refusal it must name the region, because a
// region/token mismatch and a dead token are the same bare 401 and the region is the one the
// user can check.
func TestPreflightWarningNamesTheRegion(t *testing.T) {
	diags := preflightDiags(t, 401, `{"message":"Unauthorized"}`)
	if len(diags.Warnings()) == 0 {
		t.Fatal("a refused token produced no warning at all; the 401 would then reach the user " +
			"as an unexplained failure on the first resource instead")
	}
	var joined string
	for _, w := range diags.Warnings() {
		joined += w.Summary() + " " + w.Detail()
	}
	if !strings.Contains(joined, "ca-central-1") {
		t.Errorf("the warning does not name the configured region, so it cannot help a user "+
			"distinguish a region mismatch from a revoked token. Got: %s", joined)
	}
}

// A healthy gateway must be silent. A preflight that warns on success trains users to ignore
// its warnings, which costs exactly the case above.
func TestPreflightSilentWhenHealthy(t *testing.T) {
	diags := preflightDiags(t, 200, `{"teamId":"arn:aws:connect:ca-central-1:000000000000:instance/x"}`)
	if len(diags) != 0 {
		t.Errorf("preflight was not silent on a healthy, region-matched response: %v", diags)
	}
}

// A region that disagrees with the token's own instance is worth saying, since the provider
// is then writing somewhere other than where the configuration says.
func TestPreflightWarnsOnRegionMismatch(t *testing.T) {
	diags := preflightDiags(t, 200, `{"teamId":"arn:aws:connect:us-east-1:000000000000:instance/x"}`)
	if len(diags.Warnings()) == 0 {
		t.Fatal("token resolved to us-east-1 while region is ca-central-1 and nothing was said")
	}
	if diags.HasError() {
		t.Error("a region mismatch is a warning, not an error: the configuration may still be " +
			"targeting the right place via an endpoint override")
	}
}

// A workspace-scoped or read-only token is valid but is not an account administrator, and the
// service answers it on `GET /sdk/team` with 403 "This operation requires administrator access."
// Warning that "any resource that reads or writes will fail" would be wrong for every such token.
func TestPreflightIsSilentForANonAdministratorToken(t *testing.T) {
	diags := preflightDiags(t, 403, `{"__type":"AccessDeniedException","message":"This operation requires administrator access."}`)
	if len(diags) != 0 {
		t.Fatalf("a valid non-administrator token produced diagnostics: %v", diags)
	}
}
