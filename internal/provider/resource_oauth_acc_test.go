// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// TestAccDataRequest_oauth creates an OAuth data request through the typed block, with its client
// secret held in an acxd_secret, and an external data request linked to it. It checks that the service
// stores both as sent, that an in-place change to the OAuth settings converges, and that both import
// into the typed block.
//
// It does not fetch a token: that happens only at conversation time, against a real authorization
// server, which the suite does not have. example.com is accepted because the service does not resolve a
// token endpoint's host when the data request is written.
func TestAccDataRequest_oauth(t *testing.T) {
	skipUnlessAcc(t)
	const (
		secretName = "zzprobeAccOauthSecret"
		tokenID    = "zzprobeAccOauthToken"
		apiID      = "zzprobeAccOauthApi"
	)
	cfg := func(clientID, scopes string) string {
		return fmt.Sprintf(`resource "acxd_secret" "s" {
  name        = %q
  value       = "not-a-real-secret-oauth-acceptance-probe"
  description = "acceptance probe"
}

resource "acxd_data_request" "token" {
  data_request_id = %q
  type            = "object"
  webhook = {
    implementation = "oauth"
    oauth = {
      grant_type         = "client_credentials"
      token_endpoint_url = "https://example.com/oauth/token"
      client_id          = %q
      client_secret      = "{${acxd_secret.s.name}:NLX.Secret}"
      scopes             = %q
      client_auth_method = "client_secret_basic"
    }
  }
}

resource "acxd_data_request" "api" {
  data_request_id = %q
  type            = "object"
  webhook = {
    implementation        = "external"
    method                = "GET"
    url                   = "https://example.com/webhook/"
    oauth_data_request_id = acxd_data_request.token.data_request_id
  }
}`, secretName, tokenID, clientID, scopes, apiID)
	}

	stored := func(clientID, scopes string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			c, err := accClient()
			if err != nil {
				return err
			}
			res, err := c.Do(t.Context(), "GET", "/sdk/data-requests/"+tokenID, nil)
			if err != nil {
				return err
			}
			wh, _ := res.Body["webhook"].(map[string]any)
			o, _ := wh["oauth"].(map[string]any)
			for k, want := range map[string]string{
				"grantType": "client_credentials", "tokenEndpointUrl": "https://example.com/oauth/token",
				"clientId": clientID, "clientSecret": "{" + secretName + ":NLX.Secret}",
				"scopes": scopes, "clientAuthMethod": "client_secret_basic",
			} {
				if o[k] != want {
					return fmt.Errorf("the service did not store oauth.%s as sent: got %v, want %q", k, o[k], want)
				}
			}
			res, err = c.Do(t.Context(), "GET", "/sdk/data-requests/"+apiID, nil)
			if err != nil {
				return err
			}
			api, _ := res.Body["webhook"].(map[string]any)
			if api["oauthDataRequestId"] != tokenID {
				return fmt.Errorf("the service did not store oauthDataRequestId as sent: %v", api)
			}
			return nil
		}
	}

	importCheck := func(want map[string]string) resource.ImportStateCheckFunc {
		return func(s []*terraform.InstanceState) error {
			if len(s) != 1 {
				return fmt.Errorf("expected one imported instance, got %d", len(s))
			}
			a := s[0].Attributes
			if a["webhook_json"] != "" {
				return fmt.Errorf("an OAuth webhook must import into the typed block, got webhook_json %q", a["webhook_json"])
			}
			for k, v := range want {
				if a[k] != v {
					return fmt.Errorf("imported %s = %q, want %q", k, a[k], v)
				}
			}
			return nil
		}
	}

	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg("zzprobe-client", "read write"),
				Check: resource.ComposeAggregateTestCheckFunc(
					stored("zzprobe-client", "read write"),
					resource.TestCheckResourceAttr("acxd_data_request.api", "webhook.oauth_data_request_id", tokenID),
					resource.TestCheckNoResourceAttr("acxd_data_request.token", "webhook_json"),
				),
			},
			{Config: cfg("zzprobe-client", "read write"), PlanOnly: true},
			// An in-place change: the data request is PATCHed, not replaced.
			{
				Config: cfg("zzprobe-client-2", "read"),
				Check:  stored("zzprobe-client-2", "read"),
			},
			{Config: cfg("zzprobe-client-2", "read"), PlanOnly: true},
			{
				ResourceName:  "acxd_data_request.token",
				ImportState:   true,
				ImportStateId: tokenID,
				ImportStateCheck: importCheck(map[string]string{
					"webhook.implementation":           "oauth",
					"webhook.oauth.client_id":          "zzprobe-client-2",
					"webhook.oauth.client_secret":      "{" + secretName + ":NLX.Secret}",
					"webhook.oauth.scopes":             "read",
					"webhook.oauth.client_auth_method": "client_secret_basic",
					"webhook.oauth.grant_type":         "client_credentials",
					"webhook.oauth.token_endpoint_url": "https://example.com/oauth/token",
				}),
			},
			{
				ResourceName:  "acxd_data_request.api",
				ImportState:   true,
				ImportStateId: apiID,
				ImportStateCheck: importCheck(map[string]string{
					"webhook.implementation":        "external",
					"webhook.oauth_data_request_id": tokenID,
				}),
			},
		},
	})
}
