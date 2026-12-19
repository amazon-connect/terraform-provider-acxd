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

// A least-privilege plan token holds only a workspace role, and the service answers it with a bare 401
// when it reads a role (measured 2026-12-18). acxd_role used to turn that into an error, which failed
// every plan of a configuration that manages its own plan role. These pin the three outcomes.
func runRoleRead(t *testing.T, teamStatus int, teamBody string) *resource.ReadResponse {
	t.Helper()
	var teamCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/sdk/roles/"):
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Unauthorized"}`))
		case r.URL.Path == "/sdk/team":
			teamCalls++
			w.WriteHeader(teamStatus)
			_, _ = w.Write([]byte(teamBody))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := client.New(client.Config{Endpoint: srv.URL, APIToken: "t", WorkspaceID: "ws"})
	if err != nil {
		t.Fatal(err)
	}
	s := schemaOf(t, NewRoleResource())
	st := tfsdk.State{Schema: s, Raw: objectOf(t, s, map[string]tftypes.Value{"id": tfString("role-1"), "name": tfString("plan")})}
	resp := &resource.ReadResponse{State: st}
	(&roleResource{c: c}).Read(t.Context(), resource.ReadRequest{State: st}, resp)
	if teamCalls != 1 {
		t.Errorf("want exactly one GET /sdk/team probe, got %d", teamCalls)
	}
	return resp
}

func TestRoleRead_ValidNonAdminTokenWarnsAndKeepsState(t *testing.T) {
	resp := runRoleRead(t, http.StatusForbidden, `{"message":"This operation requires administrator access."}`)
	if resp.Diagnostics.HasError() {
		t.Fatalf("a valid non-administrator token must not fail the plan: %v", resp.Diagnostics)
	}
	if len(resp.Diagnostics) != 1 || !strings.Contains(resp.Diagnostics[0].Summary(), "Could not read role role-1 with this token") {
		t.Fatalf("want one warning naming the role, got %v", resp.Diagnostics)
	}
	if resp.State.Raw.IsNull() {
		t.Error("state must be kept, not removed")
	}
}

func TestRoleRead_AdministratorTeamReadAlsoMeansTheTokenIsValid(t *testing.T) {
	resp := runRoleRead(t, http.StatusOK, `{"teamId":"arn:aws:connect:ca-central-1:123456789012:instance/x"}`)
	if resp.Diagnostics.HasError() {
		t.Fatalf("got an error: %v", resp.Diagnostics)
	}
}

func TestRoleRead_BadTokenStillFailsLoudly(t *testing.T) {
	resp := runRoleRead(t, http.StatusUnauthorized, `{"message":"Unauthorized"}`)
	if !resp.Diagnostics.HasError() || !strings.Contains(resp.Diagnostics[0].Summary(), "rejected the credential") {
		t.Fatalf("a token the probe also rejects must still be an error, got %v", resp.Diagnostics)
	}
}
