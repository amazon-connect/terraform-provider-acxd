// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Live coverage for the acxd_data_request sensitivity fix: flags set outside Terraform, on the data
// request, on a webhook header and on a request-schema property, must survive an unrelated edit,
// and an `isSensitive` in the configured schema must reach the service. On 1.2.0 the edit cleared
// all three, the provider stripped the configured mark, and the plan showed only the edit
// (measured 2026-12-04).
func TestAccDataRequestSensitive_unrelatedEditKeepsFlags(t *testing.T) {
	skipUnlessAcc(t)
	const id = "zzprobeAccDRSens"
	const addr = "acxd_data_request.t"
	path := "/sdk/data-requests/" + id
	cfg := func(extraProp, extra string) string {
		return fmt.Sprintf(`resource "acxd_data_request" "t" {
  data_request_id = %q
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    send_context   = false
    url            = "https://example.com/webhook/"
    headers        = [{ key = "X-Probe", value = "placeholder" }]
    environments   = { production = { url = "https://example.com/webhook/" } }
  }
  request_schema  = jsonencode({ type = "object", properties = { acct = { type = "string" } } })
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean", isSensitive = true }%s } })
  %s
}`, id, extraProp, extra)
	}
	schemaMark := func(body map[string]any, key, prop string) any {
		sc, _ := body[key].(map[string]any)
		props, _ := sc["properties"].(map[string]any)
		p, _ := props[prop].(map[string]any)
		return p["isSensitive"]
	}
	wantSchema := func(key, prop string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			c, err := accClient()
			if err != nil {
				return err
			}
			res, err := c.Do(t.Context(), "GET", path, nil)
			if err != nil {
				return err
			}
			if got := schemaMark(res.Body, key, prop); got != true {
				return fmt.Errorf("service %s.%s isSensitive = %v, want true", key, prop, got)
			}
			return nil
		}
	}
	live := func() (top, header any, err error) {
		c, err := accClient()
		if err != nil {
			return nil, nil, err
		}
		res, err := c.Do(t.Context(), "GET", path, nil)
		if err != nil {
			return nil, nil, err
		}
		wh, _ := res.Body["webhook"].(map[string]any)
		hs, _ := wh["headers"].([]any)
		if len(hs) > 0 {
			h0, _ := hs[0].(map[string]any)
			header = h0["sensitive"]
		}
		return res.Body["sensitive"], header, nil
	}
	want := func(top, header bool) resource.TestCheckFunc {
		return func(*terraform.State) error {
			gotTop, gotHeader, err := live()
			if err != nil {
				return err
			}
			if gotTop != top || (gotHeader == true) != header {
				return fmt.Errorf("service sensitive = %v, header sensitive = %v; want %v and %v", gotTop, gotHeader, top, header)
			}
			return nil
		}
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: cfg("", ""), Check: resource.ComposeAggregateTestCheckFunc(
				want(false, false), resource.TestCheckResourceAttr(addr, "sensitive", "false"),
				wantSchema("responseSchema", "ok"))},
			{Config: cfg("", ""), PlanOnly: true},
			{
				// Stand in for console edits: mark the data request, its header and a request-schema
				// property, sending the full record so nothing else changes.
				PreConfig: func() {
					c, err := accClient()
					if err != nil {
						t.Fatal(err)
					}
					res, err := c.Do(t.Context(), "GET", path, nil)
					if err != nil {
						t.Fatal(err)
					}
					wh, _ := res.Body["webhook"].(map[string]any)
					hs, _ := wh["headers"].([]any)
					if len(hs) == 0 {
						t.Fatal("the service returned no headers, so the scenario cannot be set up")
					}
					hs[0].(map[string]any)["sensitive"] = true
					if _, err := c.Do(t.Context(), "PATCH", path, map[string]any{
						"type": res.Body["type"], "webhook": wh, "responseSchema": res.Body["responseSchema"], "sensitive": true,
						"requestSchema": map[string]any{"type": "object", "properties": map[string]any{
							"acct": map[string]any{"type": "string", "isSensitive": true}}},
					}); err != nil {
						t.Fatalf("out-of-band PATCH failed, so the scenario was never set up: %v", err)
					}
				},
				RefreshState: true,
				Check:        resource.TestCheckResourceAttr(addr, "sensitive", "true"),
			},
			{Config: cfg(`, note = { type = "string" }`, ""), Check: resource.ComposeAggregateTestCheckFunc(
				want(true, true), resource.TestCheckResourceAttr(addr, "sensitive", "true"),
				wantSchema("requestSchema", "acct"), wantSchema("responseSchema", "ok"))},
			{Config: cfg(`, note = { type = "string" }`, ""), PlanOnly: true},
			{Config: cfg(`, note = { type = "string" }`, "sensitive = false"), Check: want(false, true)},
		},
	})
}
