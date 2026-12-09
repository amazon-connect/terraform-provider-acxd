// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Endpoint / stage resolution. Two entry points have to agree: the `endpoint` attribute,
// which the provider validates at plan time via ValidateEndpoint, and ACXD_SDK_URL, which
// only ever reaches New. Both tables below therefore exist: one for the rule, one for the
// resolution New performs with it.

func TestValidateEndpoint(t *testing.T) {
	cases := []struct {
		name     string
		endpoint string
		wantOK   bool
		// wantMsg is a substring the diagnostic must contain, so the reason stays specific
		// (a single "invalid endpoint" for every shape would pass a bare error check).
		wantMsg string
	}{
		// The empty case is only reachable through the validator: the provider can tell
		// `endpoint = ""` from an omitted attribute, and this is the error that used to be a
		// silent fall-through to the stage endpoint.
		{name: "empty string is not unset", endpoint: "", wantMsg: "does not mean unset"},
		{name: "whitespace only", endpoint: "   ", wantMsg: "only whitespace"},
		{name: "tab only", endpoint: "\t", wantMsg: "only whitespace"},
		{name: "surrounding whitespace", endpoint: " https://acxd.example.test/somestage ", wantMsg: "leading or trailing whitespace"},
		{name: "scheme-less host", endpoint: "acxd.example.com", wantMsg: "no http:// or https:// scheme"},
		{name: "scheme-less host with path", endpoint: "acxd.example.com/somestage", wantMsg: "no http:// or https:// scheme"},
		{name: "scheme relative", endpoint: "//acxd.example.test/somestage", wantMsg: "no http:// or https:// scheme"},
		{name: "unsupported scheme", endpoint: "ftp://acxd.example.test/somestage", wantMsg: `scheme "ftp"`},
		{name: "no host", endpoint: "https://", wantMsg: "no host"},
		{name: "no host with path", endpoint: "https:///somestage", wantMsg: "no host"},
		{name: "unparseable", endpoint: "https://acxd.example.test/%zz", wantMsg: "not a valid URL"},
		{name: "valid https", endpoint: "https://acxd.example.test/somestage", wantOK: true},
		{name: "valid http with port", endpoint: "http://127.0.0.1:8080/somestage", wantOK: true},
		{name: "valid https trailing slash", endpoint: "https://acxd.example.test/somestage/", wantOK: true},
		{name: "valid https no path", endpoint: "https://acxd.example.test", wantOK: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateEndpoint(tc.endpoint)
			if tc.wantOK {
				if err != nil {
					t.Fatalf("ValidateEndpoint(%q) = %v, want nil", tc.endpoint, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateEndpoint(%q) = nil, want an error", tc.endpoint)
			}
			if !strings.Contains(err.Error(), tc.wantMsg) {
				t.Errorf("ValidateEndpoint(%q) error %q does not explain the fault (want substring %q)",
					tc.endpoint, err, tc.wantMsg)
			}
			// Every rejection has to be actionable without reading this source: name BOTH ways to
			// name a target (`region` for GA, `endpoint` for a private stage), name the env var that
			// bypasses the schema, and show the gateway shape so the reader can see what is expected.
			for _, want := range []string{"endpoint", "ACXD_SDK_URL", "region", "ACXD_REGION",
				"https://api.acxd.connect."} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("ValidateEndpoint(%q) error %q does not mention %q", tc.endpoint, err, want)
				}
			}
		})
	}
}

func TestNew_endpointResolution(t *testing.T) {
	cases := []struct {
		name     string
		region   string
		endpoint string
		wantErr  bool
		wantBase string
	}{
		// An empty Endpoint reaching New means "not supplied" — an unset ACXD_SDK_URL and an
		// omitted attribute are indistinguishable by the time they get here — so it resolves
		// from the region rule rather than erroring.
		{name: "region resolves to the GA gateway", region: "ca-central-1",
			wantBase: "https://api.acxd.connect.ca-central-1.amazonaws.com"},
		{name: "a different region resolves to a different host", region: "us-east-1",
			wantBase: "https://api.acxd.connect.us-east-1.amazonaws.com"},
		{name: "endpoint overrides region", region: "ca-central-1", endpoint: "https://acxd.example.test/x",
			wantBase: "https://acxd.example.test/x"},
		{name: "trailing slash trimmed", region: "ca-central-1", endpoint: "https://acxd.example.test/x/",
			wantBase: "https://acxd.example.test/x"},
		// An endpoint alone is sufficient: that is the private-stage path, and it must not
		// require a region it would then ignore.
		{name: "endpoint alone, no region", endpoint: "https://acxd.example.test/private",
			wantBase: "https://acxd.example.test/private"},
		// Before endpoint parsing existed, each of these configured successfully and failed at
		// the first request with net/http's `unsupported protocol scheme ""` — or worse, with
		// "https://" the trailing-slash trim left the base URL "https:".
		{name: "scheme-less host", region: "ca-central-1", endpoint: "acxd.example.com", wantErr: true},
		{name: "whitespace only", region: "ca-central-1", endpoint: " ", wantErr: true},
		{name: "no host", region: "ca-central-1", endpoint: "https://", wantErr: true},
		{name: "unsupported scheme", region: "ca-central-1", endpoint: "ftp://acxd.example.test/x", wantErr: true},
		{name: "scheme relative", region: "ca-central-1", endpoint: "//acxd.example.test/x", wantErr: true},
		{name: "surrounding whitespace", region: "ca-central-1", endpoint: " https://acxd.example.test/x ", wantErr: true},
		// A bad endpoint is an error even when the region would have resolved on its own: the
		// override was written on purpose and must not be quietly discarded.
		{name: "bad endpoint does not fall back to region", region: "ca-central-1",
			endpoint: "acxd.example.com", wantErr: true},
		// NEITHER supplied is the one case that must fail closed. It used to default to the
		// a pre-production gateway, which meant a config that named no target wrote to pre-production.
		{name: "neither region nor endpoint", wantErr: true},
		// Shape-checked, so a typo fails here rather than as a DNS error mid-apply.
		{name: "region typo", region: "ca-central", wantErr: true},
		{name: "region with underscore", region: "ca_central_1", wantErr: true},
		{name: "region upper case", region: "CA-CENTRAL-1", wantErr: true},
		{name: "region is a URL", region: "https://api.acxd.connect.ca-central-1.amazonaws.com", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := New(Config{Region: tc.region, Endpoint: tc.endpoint, APIToken: "t", WorkspaceID: "w"})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("region %q endpoint %q: expected an error, got baseURL %q", tc.region, tc.endpoint, c.baseURL)
				}
				return
			}
			if err != nil {
				t.Fatalf("region %q endpoint %q: unexpected error: %v", tc.region, tc.endpoint, err)
			}
			if c.baseURL != tc.wantBase {
				t.Fatalf("region %q endpoint %q: baseURL = %q, want %q", tc.region, tc.endpoint, c.baseURL, tc.wantBase)
			}
		})
	}
}

// TestNew_noTargetFailsClosedWithBothEscapeHatches locks the message, not just the error.
//
// The predecessor of this test guarded a different hazard: `stage = "prod"` had no built-in URL, and
// the fear was that someone would "fix" it by pointing prod at the gateway. The stage table is
// gone, and with it that hazard — but the replacement one is worse and quieter. If a future change
// gives `region` a default, a configuration that names no target at all starts silently writing
// somewhere. So: naming neither must fail, and the failure must name BOTH ways to fix it, because
// which one is right depends on whether the caller wants GA or a private stage.
func TestNew_noTargetFailsClosedWithBothEscapeHatches(t *testing.T) {
	_, err := New(Config{APIToken: "t", WorkspaceID: "w"})
	if err == nil {
		t.Fatal("a config naming neither region nor endpoint resolved to a URL; it must fail closed")
	}
	for _, want := range []string{"region", "ACXD_REGION", "endpoint", "ACXD_SDK_URL",
		"api.acxd.connect."} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no-target error %q does not mention %q", err, want)
		}
	}
}

// A region is validated for SHAPE only. Asserting the absence of an allowlist is the point: a list of
// "regions ACXD supports" would be wrong the day it launches in one more, and this provider has twice
// shipped a moving fact baked into code.
func TestValidateRegion_shapeNotAllowlist(t *testing.T) {
	// Regions ACXD may well not serve today. They must still pass, because only the service knows.
	for _, r := range []string{"eu-west-1", "ap-southeast-4", "us-gov-west-1", "me-central-1", "il-central-1"} {
		if err := ValidateRegion(r); err != nil {
			t.Errorf("ValidateRegion(%q) = %v; shape is valid, so availability is the service's call", r, err)
		}
	}
	for _, r := range []string{"", "ca-central", "CA-CENTRAL-1", "ca_central_1", "ca-central-", "1-2-3"} {
		if err := ValidateRegion(r); err == nil {
			t.Errorf("ValidateRegion(%q) = nil; that is not an AWS region shape", r)
		}
	}
}

// A MISSING TOKEN FAILS THE FIRST REQUEST, NOT New(). Terraform configures the provider whenever a
// module uses it, even at `count = 0` with nothing in state, so failing in New() broke a plan that
// had nothing to call. The check moved to Do(), like the workspace check before it, so this pins that
// it was relocated, not dropped: no request is sent, and the message still names the env var and
// explains that an explicit `= ""` is not a fallback (without that sentence the error reads as a lie
// to anyone who does have the env var set).
func TestMissingToken_NewSucceedsAndDoFailsClosed(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c, err := New(Config{Endpoint: srv.URL, WorkspaceID: "w"})
	if err != nil {
		t.Fatalf("New without a token: %v; the token is only needed by a request", err)
	}
	if c.HasAPIToken() {
		t.Fatal("HasAPIToken() = true with no token configured")
	}
	res, err := c.Do(t.Context(), "GET", "/sdk/flows", nil)
	if err == nil {
		t.Fatal("Do without a token: expected an error, got nil")
	}
	if res != nil {
		t.Errorf("Do without a token returned a response: %+v", res)
	}
	if hits != 0 {
		t.Errorf("Do without a token sent %d request(s); it must send none", hits)
	}
	for _, want := range []string{"api_token", "ACXD_SDK_API_TOKEN", `= ""`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// A client with no workspace must SEND, not refuse.
//
// This replaces a test that asserted the opposite. The client used to reject every request when no
// workspace was configured, on the reasoning that the service's "Missing required header:
// x-workspace-id" reads like an SDK defect rather than a missing argument. That reasoning was sound
// and the blanket was still wrong: the service exempts its TEAM-scoped routes — /sdk/workspaces,
// /sdk/team, /sdk/users, /sdk/programmatic-users, /sdk/roles — so failing closed made all of them
// unreachable, CreateWorkspace included, which is exactly what a caller needs before they hold any
// workspace at all.
//
// So: the header is omitted when unset (an empty one is a different request from none), and the
// diagnostic is produced from the service's own refusal instead of pre-empting it.
func TestNoWorkspace_RequestIsStillSent(t *testing.T) {
	var gotHeader string
	var sawHeader bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader, sawHeader = r.Header.Get("x-workspace-id"), r.Header.Values("x-workspace-id") != nil
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	c, err := New(Config{Endpoint: srv.URL, APIToken: "t"})
	if err != nil {
		t.Fatalf("New must accept a missing workspace: %v", err)
	}
	if c.WorkspaceID() != "" {
		t.Errorf("WorkspaceID() = %q, want empty", c.WorkspaceID())
	}
	if _, err := c.Do(t.Context(), "GET", "/sdk/workspaces", nil); err != nil {
		t.Fatalf("a team-scoped route must work with no workspace configured: %v", err)
	}
	// Absent, not empty. An empty value is what the service rejects.
	if sawHeader || gotHeader != "" {
		t.Errorf("x-workspace-id was sent as %q; with none configured it must be omitted entirely", gotHeader)
	}
}

// When the service DOES refuse for want of a workspace, the caller must get the actionable message
// rather than the raw header complaint.
func TestNoWorkspace_ServiceRefusalIsTranslated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"__type":"ValidationException","message":"Missing required header: x-workspace-id"}`))
	}))
	defer srv.Close()

	c, err := New(Config{Endpoint: srv.URL, APIToken: "t"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = c.Do(t.Context(), "GET", "/sdk/flows", nil)
	if err == nil {
		t.Fatal("expected the 400 to surface as an error")
	}
	// Must name BOTH places the value can come from, because either one fixes it, and must say that
	// team-scoped resources need none — otherwise a reader concludes they always need a workspace.
	for _, want := range []string{"needs a workspace", "`workspace_id` on the resource", "provider block", "Team-scoped"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// A region whose partition uses another DNS suffix must not get a commercial-namespace endpoint
// derived for it, while an explicit endpoint, GovCloud (same suffix) and commercial regions work.
func TestNew_refusesToDeriveEndpointAcrossPartitions(t *testing.T) {
	for _, r := range []string{"cn-north-1", "cn-northwest-1", "us-iso-east-1", "us-isob-east-1", "us-isof-south-1", "eu-isoe-west-1"} {
		_, err := New(Config{Region: r, APIToken: "t", WorkspaceID: "w"})
		if err == nil || !strings.Contains(err.Error(), "endpoint") {
			t.Errorf("region %q: want an error asking for an explicit endpoint, got %v", r, err)
		}
		if _, err := New(Config{Region: r, Endpoint: "https://example.invalid", APIToken: "t", WorkspaceID: "w"}); err != nil {
			t.Errorf("region %q with an explicit endpoint must work: %v", r, err)
		}
	}
	for _, r := range []string{"ca-central-1", "us-east-1", "us-gov-west-1"} {
		c, err := New(Config{Region: r, APIToken: "t", WorkspaceID: "w"})
		if err != nil {
			t.Errorf("region %q: %v", r, err)
			continue
		}
		if want := "https://api.acxd.connect." + r + ".amazonaws.com"; c.baseURL != want {
			t.Errorf("region %q: baseURL %q, want %q", r, c.baseURL, want)
		}
	}
}

// endpointForRegion itself refuses other-suffix partitions, so the guard cannot be bypassed by a
// future caller that skips New.
func TestEndpointForRegionRefusesOtherSuffixPartitions(t *testing.T) {
	if _, err := endpointForRegion("cn-north-1"); err == nil {
		t.Fatal("endpointForRegion must refuse a China-partition region")
	}
	got, err := endpointForRegion("us-gov-west-1")
	if err != nil || got != "https://api.acxd.connect.us-gov-west-1.amazonaws.com" {
		t.Fatalf("GovCloud shares the .amazonaws.com suffix: got %q, %v", got, err)
	}
}
