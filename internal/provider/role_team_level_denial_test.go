// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// A least-privilege plan token reading a role gets one of two replies, both measured by the
// accelerator's CI plan (2026-12-19): with x-workspace-id, the administrator-only 403; without it, a
// bare 401. The first must keep state with a warning; the second must fail, naming the missing header.
func runRoleRead(t *testing.T, workspace string, status int, body string) *resource.ReadResponse {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/sdk/roles/") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c, err := client.New(client.Config{Endpoint: srv.URL, APIToken: "t", WorkspaceID: workspace})
	if err != nil {
		t.Fatal(err)
	}
	s := schemaOf(t, NewRoleResource())
	st := tfsdk.State{Schema: s, Raw: objectOf(t, s, map[string]tftypes.Value{"id": tfString("role-1"), "name": tfString("plan")})}
	resp := &resource.ReadResponse{State: st}
	(&roleResource{c: c}).Read(t.Context(), resource.ReadRequest{State: st}, resp)
	return resp
}

func TestRoleRead_NonAdministratorTokenWarnsAndKeepsState(t *testing.T) {
	resp := runRoleRead(t, "ws", http.StatusForbidden,
		`{"__type":"AccessDeniedException","message":"This operation requires administrator access."}`)
	if resp.Diagnostics.HasError() {
		t.Fatalf("a valid non-administrator token must not fail the plan: %v", resp.Diagnostics)
	}
	if len(resp.Diagnostics) != 1 || !strings.Contains(resp.Diagnostics[0].Summary(), "Could not read role role-1 with this token") ||
		!strings.Contains(resp.Diagnostics[0].Detail(), "account administrator") {
		t.Fatalf("want one warning that names the role and the reason, got %v", resp.Diagnostics)
	}
	if resp.State.Raw.IsNull() {
		t.Error("state must be kept, not removed")
	}
}

func TestRoleRead_401IsAnError(t *testing.T) {
	resp := runRoleRead(t, "ws", http.StatusUnauthorized, `{"message":"Unauthorized"}`)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics[0].Summary(), "rejected the credential") {
		t.Fatalf("a 401 must be an error, got %v", resp.Diagnostics)
	}
	if strings.Contains(resp.Diagnostics[0].Detail(), "carried no `x-workspace-id`") {
		t.Error("the request carried a workspace header, so the error must not say it did not")
	}
}
