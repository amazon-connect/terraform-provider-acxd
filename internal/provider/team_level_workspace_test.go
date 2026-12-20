// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// For acxd_role and acxd_programmatic_user, `workspace_id` only picks the request header, so a change
// to it alone must be recorded with no API call: the object itself does not change.
func TestTeamLevelWorkspaceIDChangeMakesNoAPICall(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a workspace_id-only change made a request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	c, err := client.New(client.Config{Endpoint: srv.URL, APIToken: "t"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		r    resource.Resource
		base map[string]tftypes.Value
		run  func(resource.UpdateRequest, *resource.UpdateResponse)
	}{
		{"acxd_role", NewRoleResource(), map[string]tftypes.Value{"id": tfString("role-1"), "name": tfString("plan")},
			func(req resource.UpdateRequest, resp *resource.UpdateResponse) {
				(&roleResource{c: c}).Update(t.Context(), req, resp)
			}},
		{"acxd_programmatic_user", NewProgrammaticUserResource(), map[string]tftypes.Value{"id": tfString("user-1"), "name": tfString("ci-plan")},
			func(req resource.UpdateRequest, resp *resource.UpdateResponse) {
				(&programmaticUserResource{c: c}).Update(t.Context(), req, resp)
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := schemaOf(t, tc.r)
			with := func(ws string) tfsdk.State {
				vals := map[string]tftypes.Value{"workspace_id": tfString(ws)}
				for k, v := range tc.base {
					vals[k] = v
				}
				return tfsdk.State{Schema: s, Raw: objectOf(t, s, vals)}
			}
			prior, planned := with("ws-old"), with("ws-new")
			resp := &resource.UpdateResponse{State: planned}
			tc.run(resource.UpdateRequest{State: prior, Plan: tfsdk.Plan{Schema: s, Raw: planned.Raw}}, resp)
			if resp.Diagnostics.HasError() {
				t.Fatalf("Update: %v", resp.Diagnostics)
			}
			var got string
			resp.State.GetAttribute(t.Context(), path.Root("workspace_id"), &got)
			if got != "ws-new" {
				t.Errorf("state workspace_id = %q, want the new value", got)
			}
		})
	}
}

// A 401 on a request that carried no x-workspace-id says so, because a token scoped to one workspace
// is refused without one and nothing else in the checklist names it.
func TestRoleReadErrorNamesAMissingWorkspaceHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-workspace-id") != "" {
			t.Errorf("no workspace is configured, but %s carried x-workspace-id", r.URL.Path)
		}
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Unauthorized"}`))
	}))
	defer srv.Close()
	c, err := client.New(client.Config{Endpoint: srv.URL, APIToken: "t"})
	if err != nil {
		t.Fatal(err)
	}
	s := schemaOf(t, NewRoleResource())
	st := tfsdk.State{Schema: s, Raw: objectOf(t, s, map[string]tftypes.Value{"id": tfString("role-1"), "name": tfString("plan")})}
	resp := &resource.ReadResponse{State: st}
	(&roleResource{c: c}).Read(t.Context(), resource.ReadRequest{State: st}, resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("a 401 must be an error")
	}
	if d := resp.Diagnostics[0].Detail(); !strings.Contains(d, "carried no `x-workspace-id` header") {
		t.Errorf("the error must say the request carried no workspace header:\n%s", d)
	}
}
