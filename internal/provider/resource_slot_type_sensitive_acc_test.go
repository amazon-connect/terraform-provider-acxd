// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Live coverage for the slot type `sensitive` fix. The fake-backed tests in
// slot_type_sensitive_e2e_test.go assume how the service answers; these check those assumptions
// against the service itself.

// liveSlotSensitive reads `sensitive` straight from the service. present is false when the
// response has no `sensitive` key at all, which is the case that leaves import with a null state.
func liveSlotSensitive(t *testing.T, id string) (v any, present bool, err error) {
	t.Helper()
	c, err := accClient()
	if err != nil {
		return nil, false, err
	}
	res, err := c.Do(t.Context(), "GET", "/sdk/slot-types/"+id, nil)
	if err != nil {
		return nil, false, err
	}
	v, present = res.Body["sensitive"]
	return v, present, nil
}

func liveSlotPatch(t *testing.T, id string, body map[string]any) {
	t.Helper()
	c, err := accClient()
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	if _, err := c.Do(t.Context(), "PATCH", "/sdk/slot-types/"+id, body); err != nil {
		t.Fatalf("out-of-band PATCH %s failed, so the scenario was never set up: %v", id, err)
	}
}

func liveSlotWant(t *testing.T, id string, want bool, why string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		v, present, err := liveSlotSensitive(t, id)
		if err != nil {
			return err
		}
		if !present || v != want {
			return fmt.Errorf("service sensitive = %v (present %v), want %v: %s", v, present, want, why)
		}
		return nil
	}
}

// TestAccSlotTypeSensitive_serviceSemantics asks the service the three questions the fix rests on,
// with no Terraform in the way: what a create without `sensitive` stores, whether a read returns the
// key, and what a PATCH that omits it does. Measured 2026-12-02: false, always, and a PATCH that omits
// it reset it to false. Measured 2026-12-08 in ca-central-1, after a service fix: the PATCH keeps it.
func TestAccSlotTypeSensitive_serviceSemantics(t *testing.T) {
	skipUnlessAcc(t)
	testAccPreCheck(t)
	const id = "zzprobeAccSensSemantics"
	c, err := accClient()
	if err != nil {
		t.Fatal(err)
	}
	vals := []any{map[string]any{"value": "alpha"}}
	if _, err := c.Do(t.Context(), "POST", "/sdk/slot-types", map[string]any{"slotTypeId": id, "values": vals}); err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() {
		// Not t.Context(): it is already canceled when Cleanup runs.
		if _, err := c.Do(context.Background(), "DELETE", "/sdk/slot-types/"+id, nil); err != nil {
			t.Errorf("cleanup DELETE %s failed; the sweeper will catch it: %v", id, err)
		}
	})

	v, present, err := liveSlotSensitive(t, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("create without sensitive: read returns sensitive=%v, key present=%v", v, present)
	if !present {
		t.Logf("the read omitted sensitive, so an import of this slot type leaves state null")
	}
	if present && v != false {
		t.Errorf("the service defaults sensitive to %v, but the provider records an omitted create as false", v)
	}

	liveSlotPatch(t, id, map[string]any{"values": vals, "sensitive": true})
	if v, _, _ := liveSlotSensitive(t, id); v != true {
		t.Fatalf("PATCH sensitive=true did not land: %v", v)
	}

	// A PATCH that leaves `sensitive` out keeps it, since a service fix deployed by 2026-12-08. Before
	// that it stored false, which is why the provider sends the state value rather than omitting the
	// field, and why the fake in slot_type_sensitive_e2e_test.go still models the old behavior: the
	// provider has to be right against both. This pins the fixed behavior so a regression shows here.
	liveSlotPatch(t, id, map[string]any{"values": vals, "description": "edited without sensitive"})
	v, present, err = liveSlotSensitive(t, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PATCH omitting sensitive on a sensitive slot type: read returns sensitive=%v, present=%v", v, present)
	if v != true {
		t.Errorf("a PATCH that omits sensitive reset it to %v: the service fix that keeps it has regressed. The provider still sends the value, so it is unaffected", v)
	}
}

// TestAccSlotTypeSensitive_unrelatedEditKeepsRedaction is the defect end to end: redaction turned
// on outside Terraform, adopted on refresh, then a description edit with `sensitive` still omitted.
func TestAccSlotTypeSensitive_unrelatedEditKeepsRedaction(t *testing.T) {
	skipUnlessAcc(t)
	const id = "zzprobeAccSensEdit"
	const addr = "acxd_slot_type.t"
	cfg := func(desc, extra string) string {
		return fmt.Sprintf(`resource "acxd_slot_type" "t" {
  slot_type_id = %q
  description  = %q
  values       = [{ value = "alpha" }]
  %s
}`, id, desc, extra)
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: cfg("first", ""), Check: resource.TestCheckResourceAttr(addr, "sensitive", "false")},
			{
				// Redaction switched on outside Terraform, as the console would.
				PreConfig: func() {
					liveSlotPatch(t, id, map[string]any{"values": []any{map[string]any{"value": "alpha"}}, "sensitive": true})
				},
				RefreshState: true,
				Check:        resource.TestCheckResourceAttr(addr, "sensitive", "true"),
			},
			{
				Config: cfg("second", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					liveSlotWant(t, id, true, "an edit to the description alone turned redaction off"),
					resource.TestCheckResourceAttr(addr, "sensitive", "true"),
				),
			},
			{Config: cfg("second", ""), PlanOnly: true},
			{ResourceName: addr, ImportState: true, ImportStateVerify: true},
			{
				Config: cfg("second", "sensitive = false"),
				Check:  liveSlotWant(t, id, false, "an explicit false must turn redaction off"),
			},
		},
	})
}
