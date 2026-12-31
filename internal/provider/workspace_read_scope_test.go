// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// A REFRESH OF acxd_workspace NAMES THE WORKSPACE IT READS. A configuration that creates its own
// workspace cannot set the provider's workspace_id (Terraform forbids provider configuration that
// depends on a managed resource), so each resource carries its own, and the workspace resource
// has none. Its Read then went out with no x-workspace-id at all. An administrator token does not
// mind, but a workspace-scoped token, the kind a merge-request plan uses, is refused without the
// header, and a refusal there fails the whole plan. So when neither the resource nor the provider
// names a workspace, Read scopes the request to the workspace being read. When one is set, it wins,
// exactly as before.
func TestWorkspaceReadSendsItsOwnIDWhenNoOtherWorkspaceIsSet(t *testing.T) {
	requireTerraformBinary(t)
	const own = "0f0e0d0c-0000-4000-8000-000000000001"

	cases := []struct {
		name, providerWS, resourceWS, want string
	}{
		{name: "neither set: its own id", want: own},
		{name: "provider workspace_id wins", providerWS: "provider-ws", want: "provider-ws"},
		{name: "resource workspace_id wins", resourceWS: "resource-ws", want: "resource-ws"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The provider falls back to these, so a shell or CI job that sets one would decide the result.
			t.Setenv("ACXD_WORKSPACE_ID", "")
			t.Setenv("NLX_WORKSPACE_ID", "")
			var mu sync.Mutex
			var reads []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body := map[string]any{"workspaceId": own, "name": "zzunit", "createdAt": "2026-12-17T00:00:00Z", "updatedAt": "2026-12-17T00:00:00Z"}
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/sdk/workspaces":
					writeJSON(w, http.StatusCreated, body)
				case r.Method == http.MethodGet && r.URL.Path == "/sdk/workspaces/"+own:
					mu.Lock()
					if _, sent := r.Header["X-Workspace-Id"]; sent {
						reads = append(reads, r.Header.Get("x-workspace-id"))
					} else {
						reads = append(reads, "(none)")
					}
					mu.Unlock()
					writeJSON(w, http.StatusOK, body)
				case r.Method == http.MethodDelete:
					w.WriteHeader(http.StatusNoContent)
				default:
					writeJSON(w, http.StatusOK, map[string]any{})
				}
			}))
			t.Cleanup(srv.Close)

			provider := fmt.Sprintf("provider \"acxd\" {\n  endpoint  = %q\n  api_token = \"fake-token-for-local-test\"\n", srv.URL)
			if tc.providerWS != "" {
				provider += fmt.Sprintf("  workspace_id = %q\n", tc.providerWS)
			}
			res := "resource \"acxd_workspace\" \"w\" {\n  name = \"zzunit\"\n"
			if tc.resourceWS != "" {
				res += fmt.Sprintf("  workspace_id = %q\n", tc.resourceWS)
			}
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    []resource.TestStep{{Config: provider + "}\n" + res + "}\n"}},
			})

			mu.Lock()
			defer mu.Unlock()
			if len(reads) == 0 {
				t.Fatal("no GET /sdk/workspaces/{id} was sent; the test did not exercise Read")
			}
			for _, got := range reads {
				if got != tc.want {
					t.Fatalf("Read sent x-workspace-id %s, want %s (all reads: %s)", got, tc.want, strings.Join(reads, ", "))
				}
			}
		})
	}
}
