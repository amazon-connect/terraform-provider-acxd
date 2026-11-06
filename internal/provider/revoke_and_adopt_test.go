// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Removing `permissions` from a role's configuration must revoke the grants. The update used to
// omit the field, as it does for a list the configuration never managed, so every grant stayed in
// force while state, and every later plan, reported none. Found by the CSE snapshot scan.
//
// Runs the real Terraform CLI against a local fake of the roles API, so it skips where no terraform
// binary is available; see write_only_e2e_test.go.
func TestRoleRemovingPermissionsRevokesThem(t *testing.T) {
	requireTerraformBinary(t)
	var mu sync.Mutex
	var role map[string]any
	var lastPatch map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/sdk/roles":
			perms, _ := body["permissions"].([]any)
			if perms == nil {
				perms = []any{}
			}
			role = map[string]any{"roleId": "r1", "name": body["name"], "type": body["type"],
				"description": body["description"], "permissions": perms}
			writeJSON(w, http.StatusCreated, role)
		case r.Method == http.MethodGet && r.URL.Path == "/sdk/roles/r1" && role != nil:
			writeJSON(w, http.StatusOK, role)
		case r.Method == http.MethodPatch && r.URL.Path == "/sdk/roles/r1" && role != nil:
			lastPatch = body
			for k, v := range body {
				role[k] = v
			}
			writeJSON(w, http.StatusOK, role)
		case r.Method == http.MethodDelete && r.URL.Path == "/sdk/roles/r1":
			role = nil
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/sdk/roles/r1":
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
		default:
			http.Error(w, `{"message":"Missing Authentication Token"}`, http.StatusForbidden)
		}
	}))
	defer srv.Close()

	cfg := func(perms string) string {
		return woProviderBlock(srv.URL) + `
resource "acxd_role" "t" {
  name        = "revoke probe"
  type        = "studio"
  description = "revoke probe"` + perms + `
}`
	}
	granted := cfg(`
  permissions = [{ permission_id = "ds:ViewAnalytics", effect = "allow" }]`)
	revoked := cfg("")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: granted, Check: resource.TestCheckResourceAttr("acxd_role.t", "permissions.#", "1")},
			{
				Config: revoked,
				Check: func(*terraform.State) error {
					mu.Lock()
					defer mu.Unlock()
					sent, ok := lastPatch["permissions"].([]any)
					if !ok || len(sent) != 0 {
						return fmt.Errorf("the update after removing permissions sent permissions = %#v, want []",
							lastPatch["permissions"])
					}
					if held, _ := role["permissions"].([]any); len(held) != 0 {
						return fmt.Errorf("the role still holds %d grant(s) after its permissions were removed",
							len(held))
					}
					return nil
				},
			},
		},
	})
}

// After a 5xx on create, the service may have created the application anyway, so the provider lists
// applications to find it. Names are not unique: it used to adopt the LAST application with the name,
// which could be one that already existed, built in the console or by another configuration, and a
// later destroy would then delete it. Now only an id absent before the POST, and exactly one, is
// adopted. Found by the CSE snapshot scan.
func TestApplicationAdoptsOnlyANewUnambiguousID(t *testing.T) {
	const name = "insurance-assistant"
	list := func(items ...map[string]any) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != "/sdk/applications" {
				http.Error(w, `{"message":"unexpected"}`, http.StatusTeapot)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"items": items})
		})
	}
	app := func(id, n string) map[string]any { return map[string]any{"applicationId": id, "name": n} }
	before := map[string]bool{"old1": true}
	r := &applicationResource{}

	for _, tc := range []struct {
		name    string
		h       http.Handler
		before  map[string]bool
		berr    error
		wantID  string
		wantWhy string
	}{
		{name: "only the pre-existing application has the name", h: list(app("old1", name), app("x", "other")),
			before: before},
		{name: "one new application appeared", h: list(app("old1", name), app("new1", name)),
			before: before, wantID: "new1"},
		{name: "two new applications appeared", h: list(app("old1", name), app("new1", name), app("new2", name)),
			before: before, wantWhy: "2 applications named"},
		{name: "the listing before the POST failed", h: list(app("new1", name)),
			berr: errors.New("boom"), wantWhy: "could not list applications before the create"},
		{name: "the listing after the failure failed",
			h: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, `{"message":"Forbidden"}`, http.StatusForbidden)
			}),
			before: before, wantWhy: "listing applications afterwards also failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, tc.h)
			id, why := r.adoptCreated(t.Context(), c, name, tc.before, tc.berr)
			if id != tc.wantID {
				t.Errorf("adopted %q, want %q", id, tc.wantID)
			}
			if tc.wantWhy == "" && why != "" {
				t.Errorf("explanation = %q, want none", why)
			}
			if tc.wantWhy != "" && !strings.Contains(why, tc.wantWhy) {
				t.Errorf("explanation = %q, want it to contain %q", why, tc.wantWhy)
			}
		})
	}
}

// idsByName reads every page and accepts either id field the handlers use.
func TestApplicationIDsByNameFollowsPagesAndBothIDFields(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("nextToken") == "" {
			writeJSON(w, http.StatusOK, map[string]any{"nextToken": "p2", "items": []any{
				map[string]any{"applicationId": "a1", "name": "n"},
				map[string]any{"applicationId": "b1", "name": "other"},
			}})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{map[string]any{"id": "a2", "name": "n"}}})
	}))
	ids, err := (&applicationResource{}).idsByName(t.Context(), c, "n")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || !ids["a1"] || !ids["a2"] {
		t.Errorf("ids = %v, want a1 and a2", ids)
	}
}
