// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Regression locks for the LIST-fallback read path and the response keys each hydrate()
// depends on. Both bugs these cover were found by running the acceptance suite live, and both
// were INVISIBLE to a create-only test:
//
// 1. listFind used to return only a bool, so a resource whose domain has no GET-by-id route
// confirmed existence and hydrated nothing — `terraform import` returned a resource with
// only its name. Live proof: GET /sdk/analytics-tags/{name} answers 403 (unmatched route)
// while LIST returns the full object.
// returns `id`, so that Computed attribute was permanently null.
//
// These are unit tests against an httptest server rather than acceptance tests so the keys
// stay locked without needing credentials.

// newTestClient points the real client at a local test server, so the request/response
// plumbing under test is the production path.
func newTestClient(t *testing.T, h http.Handler) *client.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := client.New(client.Config{
		Endpoint:    srv.URL,
		Region:      "ca-central-1",
		APIToken:    "test-token",
		WorkspaceID: "test-workspace",
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	return c
}

func TestListFindReturnsTheItemForHydration(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"items":[
			{"name":"other","type":"negative"},
			{"name":"wanted","type":"positive","description":"hydrate me"}
		]}`))
	}))

	lr := listFindErr(context.Background(), c, "/sdk/analytics-tags", "name", "wanted")
	found, item := lr.found, lr.item
	if found != existsYes {
		t.Fatalf("existence = %v, want existsYes", found)
	}
	// The point of the fix: the caller must be able to hydrate from what LIST returned.
	if item == nil {
		t.Fatal("item is nil: a degraded read cannot hydrate, so import would return a bare resource")
	}
	if got, _ := item["type"].(string); got != "positive" {
		t.Errorf(`item["type"] = %q, want "positive"`, got)
	}
	if got, _ := item["description"].(string); got != "hydrate me" {
		t.Errorf(`item["description"] = %q, want "hydrate me"`, got)
	}
}

func TestListFindAbsentVersusInconclusive(t *testing.T) {
	// Absent: LIST succeeded and the item is genuinely not there → safe to remove from state.
	t.Run("absent is existsNo", func(t *testing.T) {
		c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"name":"someone-else"}]}`))
		}))
		lr := listFindErr(context.Background(), c, "/sdk/analytics-tags", "name", "missing")
		found, item := lr.found, lr.item
		if found != existsNo {
			t.Errorf("existence = %v, want existsNo", found)
		}
		if item != nil {
			t.Errorf("item = %v, want nil when not found", item)
		}
	})

	// Failed LIST must NOT be read as deletion. Inferring absence from a failed check once
	// made Terraform plan a re-create of three live context attributes.
	t.Run("failed list is existsUnknown, never existsNo", func(t *testing.T) {
		c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"message":"boom"}`))
		}))
		found := listFindErr(context.Background(), c, "/sdk/analytics-tags", "name", "whatever").found
		if found == existsNo {
			t.Fatal("a failed LIST was reported as existsNo: this deletes live resources from state")
		}
		if found != existsUnknown {
			t.Errorf("existence = %v, want existsUnknown", found)
		}
	})

	// An unexpected body shape is inconclusive too — not "absent".
	t.Run("unexpected shape is existsUnknown", func(t *testing.T) {
		c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"unexpected":"shape"}`))
		}))
		found := listFindErr(context.Background(), c, "/sdk/analytics-tags", "name", "whatever").found
		if found != existsUnknown {
			t.Errorf("existence = %v, want existsUnknown", found)
		}
	})
}

// TestHydrateFromListItem locks each hydrate() against the response keys the service actually
// uses. These are the exact shapes captured from live the service responses.
func TestHydrateFromListItem(t *testing.T) {
	t.Run("analytics_tag", func(t *testing.T) {
		m := analyticsTagModel{Name: types.StringValue("t")}
		m.hydrate(map[string]any{"name": "t", "type": "positive", "description": "d"})
		if m.Type.ValueString() != "positive" || m.Description.ValueString() != "d" {
			t.Errorf("type=%q description=%q; both must hydrate or import loses them",
				m.Type.ValueString(), m.Description.ValueString())
		}
	})

	t.Run("modality reads under schema, not top level", func(t *testing.T) {
		m := modalityModel{ModalityID: types.StringValue("m")}
		m.hydrate(map[string]any{"modalityId": "m", "schema": map[string]any{
			"type": "object", "description": "d",
		}})
		if m.Type.ValueString() != "object" {
			t.Errorf("type = %q, want object (modality fields live under `schema`)", m.Type.ValueString())
		}
		if m.Description.ValueString() != "d" {
			t.Errorf("description = %q, want d", m.Description.ValueString())
		}
	})

	t.Run("secret hydrates description but never the value", func(t *testing.T) {
		m := secretModel{
			Name:  types.StringValue("s"),
			Value: types.StringValue("configured-value"),
		}
		// A response that (hypothetically) echoed a value must not overwrite state: blanking
		// it would make the next apply push an empty secret.
		m.hydrate(map[string]any{"description": "d", "secretValue": "leaked-from-server"})
		if m.Description.ValueString() != "d" {
			t.Errorf("description = %q, want d", m.Description.ValueString())
		}
		if m.Value.ValueString() != "configured-value" {
			t.Errorf("value = %q: hydrate must never touch the secret value", m.Value.ValueString())
		}
	})

	t.Run("guardrail", func(t *testing.T) {
		m := guardrailModel{Name: types.StringValue("g"), Active: types.BoolValue(true)}
		m.hydrate(map[string]any{"name": "g", "trigger": "output", "active": false})
		if m.Trigger.ValueString() != "output" {
			t.Errorf("trigger = %q, want output", m.Trigger.ValueString())
		}
		if m.Active.ValueBool() {
			t.Error("active must reflect the server so a console toggle shows up as drift")
		}
	})
}

func TestKBOperationInProgressOnlyMatchesTheAsyncError(t *testing.T) {
	// Only the async "still in-progress" 400 may be retried. Retrying any other 400 would
	// spin for the full deadline on a config error the user needs to see immediately.
	cases := []struct {
		name   string
		status int
		err    error
		want   bool
	}{
		{"async in-progress 400 retries", 400,
			errTest(`400: {"__type":"ValidationException","message":"Knowledge base creation or deletion is still in-progress."}`), true},
		{"other 400 does not retry", 400,
			errTest(`400: {"__type":"ValidationException","message":"type must be one of ..."}`), false},
		{"404 does not retry here", 404, errTest("404: not found"), false},
		{"nil response does not retry", 0, errTest("dial tcp: refused"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var res *client.Response
			if tc.status != 0 {
				res = &client.Response{Status: tc.status}
			}
			if got := kbOperationInProgress(res, tc.err); got != tc.want {
				t.Errorf("kbOperationInProgress = %v, want %v", got, tc.want)
			}
		})
	}
}

type errTest string

func (e errTest) Error() string { return string(e) }

// TestListFindErrFollowsPagination is the regression lock for a false-negative read.
//
// Measured against the service: LIST is paginated (`GET /sdk/flows?maxResults=1` answers
// with a `nextToken`). A single-page read therefore reports any record past page 1 as ABSENT,
// which is the worst wrong answer available here — for context-variables and analytics-tags,
// whose `GET …/{name}` is a 403 unmatched route, this fallback is the ONLY read path, so a false
// "absent" makes Terraform plan a create for a record that exists and the create then conflicts.
func TestListFindErrFollowsPagination(t *testing.T) {
	// page 0 holds someone else's record; the wanted one is only reachable via nextToken.
	pages := [][]map[string]any{
		{{"name": "someoneElses"}},
		{{"name": "otherTesters"}},
		{{"name": "wanted", "description": "found on page 3"}},
	}
	var gotTokens []string
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := r.URL.Query().Get("nextToken")
		gotTokens = append(gotTokens, tok)
		idx := 0
		if tok != "" {
			idx, _ = strconv.Atoi(tok)
		}
		body := map[string]any{"items": pages[idx]}
		if idx+1 < len(pages) {
			body["nextToken"] = strconv.Itoa(idx + 1)
		}
		w.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))

	lr := listFindErr(context.Background(), c, "/sdk/analytics-tags", "name", "wanted")
	if lr.found != existsYes {
		t.Fatalf("found = %v, want existsYes: a record on page 3 was reported as absent, which is "+
			"the single-page bug this test exists for (err: %v)", lr.found, lr.err)
	}
	if d, _ := lr.item["description"].(string); d != "found on page 3" {
		t.Errorf("the wrong page's item was returned: %#v", lr.item)
	}
	if len(gotTokens) != 3 {
		t.Errorf("requested %d pages (%v), want 3", len(gotTokens), gotTokens)
	}
}

// TestListFindErrStopsPagingOnceFound keeps the fix from turning every read into a full walk of
// a 200+ record collection.
func TestListFindErrStopsPagingOnceFound(t *testing.T) {
	calls := 0
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("content-type", "application/json")
		// Always advertises another page; the helper must stop anyway because page 1 matched.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items":     []map[string]any{{"name": "wanted"}},
			"nextToken": "keep-going",
		})
	}))
	if lr := listFindErr(context.Background(), c, "/sdk/analytics-tags", "name", "wanted"); lr.found != existsYes {
		t.Fatalf("found = %v, want existsYes", lr.found)
	}
	if calls != 1 {
		t.Errorf("made %d requests, want 1: paging past a match walks the whole collection", calls)
	}
}

// TestListFindErrUnwalkableListingIsInconclusive covers the two pathological servers. Neither
// may answer existsNo: absence is only ever concluded from a page that reports no more data,
// because absence is what makes Terraform plan a create for a record that may well exist.
func TestListFindErrUnwalkableListingIsInconclusive(t *testing.T) {
	for _, tc := range []struct {
		name  string
		token func(seen string) string
	}{
		// Stuck: the same token forever. Caught by the repeated-token guard on page 2.
		{"repeats one token", func(string) string { return "stuck" }},
		// Endless: a genuinely new token every page. Only the hard page cap stops this.
		{"never terminates", func(seen string) string {
			n, _ := strconv.Atoi(seen)
			return strconv.Itoa(n + 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runUnwalkable(t, tc.token)
		})
	}
}

func runUnwalkable(t *testing.T, token func(seen string) string) {
	t.Helper()
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items":     []map[string]any{{"name": "notTheOne"}},
			"nextToken": token(r.URL.Query().Get("nextToken")),
		})
	}))
	lr := listFindErr(context.Background(), c, "/sdk/analytics-tags", "name", "wanted")
	if lr.found != existsUnknown {
		t.Errorf("found = %v, want existsUnknown: giving up mid-collection must never read as absent", lr.found)
	}
	if lr.err == nil {
		t.Error("an inconclusive result must carry its reason")
	}
}

// TestSecretResolveIsSensitive is the regression lock for a state/wire disagreement.
//
// Both write paths used to record `is_sensitive = true` whenever the config was silent, while
// body() OMITS isSensitive from the request in exactly that case — so state asserted a value the
// service had never been told. It survived because the attribute is Optional+Computed (an
// empty-plan check passes on whatever state holds) and because acxd_secret has no import step to
// compare against: the API never returns secretValue, so ImportStateVerify cannot pass at all.
func TestSecretResolveIsSensitive(t *testing.T) {
	tests := []struct {
		name        string
		config      types.Bool // what the practitioner wrote
		createBody  string     // the POST response
		getBody     string     // the follow-up GET response, used only if the POST lacked it
		want        bool
		wantGetCall bool
		wantWarning bool
	}{{
		name:       "the service's value is taken from the write response",
		config:     types.BoolNull(),
		createBody: `{"name":"s","isSensitive":false}`,
		want:       false,
	}, {
		// The whole point: the old code would have said true here.
		name:       "a service value of false is honoured, not overwritten with true",
		config:     types.BoolUnknown(),
		createBody: `{"name":"s","isSensitive":false}`,
		want:       false,
	}, {
		name:        "a write response without the field triggers a read",
		config:      types.BoolNull(),
		createBody:  `{"name":"s"}`,
		getBody:     `{"name":"s","isSensitive":true}`,
		want:        true,
		wantGetCall: true,
	}, {
		name:        "neither source has it: false, and a warning rather than a silent guess",
		config:      types.BoolNull(),
		createBody:  `{"name":"s"}`,
		getBody:     `{"name":"s"}`,
		want:        false,
		wantGetCall: true,
		wantWarning: true,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gets := 0
			c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("content-type", "application/json")
				if r.Method == http.MethodGet {
					gets++
					_, _ = w.Write([]byte(tc.getBody))
					return
				}
				_, _ = w.Write([]byte(tc.createBody))
			}))
			res, err := c.Do(context.Background(), "POST", "/sdk/secrets", map[string]any{"name": "s"})
			if err != nil {
				t.Fatalf("fake POST failed: %v", err)
			}
			m := secretModel{Name: types.StringValue("s"), IsSensitive: tc.config}
			var diags diag.Diagnostics
			(&secretResource{c: c}).resolveIsSensitive(context.Background(), &m, res, &diags)

			if m.IsSensitive.IsNull() || m.IsSensitive.IsUnknown() {
				t.Fatal("is_sensitive left unresolved: a Computed attribute must not be unknown after apply")
			}
			if m.IsSensitive.ValueBool() != tc.want {
				t.Errorf("is_sensitive = %v, want %v", m.IsSensitive.ValueBool(), tc.want)
			}
			if (gets > 0) != tc.wantGetCall {
				t.Errorf("follow-up GET happened=%v, want %v", gets > 0, tc.wantGetCall)
			}
			if diags.WarningsCount() > 0 != tc.wantWarning {
				t.Errorf("warning=%v, want %v", diags.WarningsCount() > 0, tc.wantWarning)
			}
		})
	}
}

// TestSecretResolveIsSensitive_KeepsConfiguredValue is the constraint that makes the order above
// mandatory rather than a preference: a config-supplied value is the PLANNED value, and the
// framework rejects post-apply state that differs from it.
func TestSecretResolveIsSensitive_KeepsConfiguredValue(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		// The service disagrees with the config. State must still match the plan.
		_, _ = w.Write([]byte(`{"name":"s","isSensitive":false}`))
	}))
	res, _ := c.Do(context.Background(), "POST", "/sdk/secrets", map[string]any{"name": "s"})
	m := secretModel{Name: types.StringValue("s"), IsSensitive: types.BoolValue(true)}
	var diags diag.Diagnostics
	(&secretResource{c: c}).resolveIsSensitive(context.Background(), &m, res, &diags)
	if !m.IsSensitive.ValueBool() {
		t.Error("overwrote a configured value with the service's: that is 'Provider produced " +
			"inconsistent result after apply', not drift detection")
	}
}
