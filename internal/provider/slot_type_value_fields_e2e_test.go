// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// A slot type value's fields set outside Terraform must survive an unrelated update.
//
// The service replaces `values` wholesale on a PATCH (the fake does the same), so before 1.6.0 adding
// a synonym erased each value's choicePayload, skipTraining and skipTranslation (measured live
// 2026-12-22). Two things now prevent it: the modeled fields are planned from the value with the same
// `value` when the configuration omits them, and Update carries over every other input field the
// service holds, here `translated`, which the provider does not model at all.

func (f *fakeSlotTypes) setValueFields(id, value string, fields map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, it := range f.objects["/sdk/slot-types/"+id]["values"].([]any) {
		if v := it.(map[string]any); v["value"] == value {
			for k, x := range fields {
				v[k] = x
			}
		}
	}
}

func (f *fakeSlotTypes) serverValue(id, value string, want map[string]any) resource.TestCheckFunc {
	return func(*terraform.State) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, it := range f.objects["/sdk/slot-types/"+id]["values"].([]any) {
			v := it.(map[string]any)
			if v["value"] != value {
				continue
			}
			for k, w := range want {
				if !reflect.DeepEqual(v[k], w) {
					return fmt.Errorf("server value %q: %s = %#v, want %#v; PATCH bodies sent: %v", value, k, v[k], w, f.patches)
				}
			}
			return nil
		}
		return fmt.Errorf("server has no value %q", value)
	}
}

func TestSlotTypeValueFields_UnrelatedEditKeepsThem(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeSlotTypes{objects: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	const id = "zzprobeValueFields"
	const addr = "acxd_slot_type.t"
	cfg := func(values string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "acxd_slot_type" "t" {
  slot_type_id = %q
  values       = %s
}`, id, values)
	}
	kept := map[string]any{"choicePayload": "payloadA", "skipTraining": true, "skipTranslation": true, "translated": true}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg(`[{ value = "alpha" }]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(addr, "values.0.skip_training"),
					resource.TestCheckNoResourceAttr(addr, "values.0.choice_payload"),
				),
			},
			{
				// Set in the console. Refresh adopts the three modeled fields.
				PreConfig: func() { fake.setValueFields(id, "alpha", kept) },
				Config:    cfg(`[{ value = "alpha" }]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(addr, "values.0.skip_training", "true"),
					resource.TestCheckResourceAttr(addr, "values.0.skip_translation", "true"),
					resource.TestCheckResourceAttr(addr, "values.0.choice_payload", "payloadA"),
				),
			},
			{
				// An unrelated edit: a synonym, and a new value inserted BEFORE alpha, so position and
				// identity disagree. Every field must stay with alpha, including the unmodeled one.
				Config: cfg(`[{ value = "beta" }, { value = "alpha", synonyms = ["a"] }]`),
				Check: resource.ComposeAggregateTestCheckFunc(
					fake.serverValue(id, "alpha", kept),
					fake.serverValue(id, "beta", map[string]any{"choicePayload": nil, "skipTraining": nil, "translated": nil}),
					resource.TestCheckResourceAttr(addr, "values.1.choice_payload", "payloadA"),
					resource.TestCheckNoResourceAttr(addr, "values.0.choice_payload"),
				),
			},
			{
				Config:             cfg(`[{ value = "beta" }, { value = "alpha", synonyms = ["a"] }]`),
				PlanOnly:           true,
				ExpectNonEmptyPlan: false,
			},
			{
				// Set explicitly, the configuration wins.
				Config: cfg(`[{ value = "beta" }, { value = "alpha", synonyms = ["a"], skip_training = false, choice_payload = "payloadB" }]`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(addr, plancheck.ResourceActionUpdate),
				}},
				Check: fake.serverValue(id, "alpha", map[string]any{"skipTraining": false, "choicePayload": "payloadB", "skipTranslation": true, "translated": true}),
			},
			{
				Config:   cfg(`[{ value = "beta" }, { value = "alpha", synonyms = ["a"], skip_training = false, choice_payload = "payloadB" }]`),
				PlanOnly: true,
			},
		},
	})
}

func TestKeepUnmodeledKeys(t *testing.T) {
	out := []any{
		map[string]any{"value": "alpha", "synonyms": []any{}},
		map[string]any{"value": "beta", "choicePayload": "mine"},
		map[string]any{"value": "gamma"},
	}
	current := []any{
		map[string]any{"value": "alpha", "valueId": "v1", "choicePayload": "p", "createdAt": "2026-01-01", "description": "old"},
		map[string]any{"value": "beta", "choicePayload": "theirs", "skipTraining": true},
	}
	keepUnmodeledKeys(out, current, "value", []string{"value", "valueId", "choicePayload", "skipTraining", "description"}, "description")
	want := []any{
		// valueId and choicePayload carried over; createdAt is not an input field; description is clearable.
		map[string]any{"value": "alpha", "synonyms": []any{}, "valueId": "v1", "choicePayload": "p"},
		// the item's own value wins over the held one
		map[string]any{"value": "beta", "choicePayload": "mine", "skipTraining": true},
		// nothing held for gamma
		map[string]any{"value": "gamma"},
	}
	if !reflect.DeepEqual(out, want) {
		t.Errorf("got  %#v\nwant %#v", out, want)
	}
}

func TestRefreshKeyedValues(t *testing.T) {
	cases := []struct {
		name  string
		prior types.Bool
		wire  any
		want  types.Bool
	}{
		{"wire true", types.BoolNull(), true, types.BoolValue(true)},
		{"wire false", types.BoolValue(true), false, types.BoolValue(false)},
		{"absent, prior false kept", types.BoolValue(false), nil, types.BoolValue(false)},
		{"absent, prior true is drift", types.BoolValue(true), nil, types.BoolNull()},
		{"absent, prior null", types.BoolNull(), nil, types.BoolNull()},
	}
	for _, c := range cases {
		if got := refreshKeyedBool(c.prior, c.wire); !got.Equal(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if got := refreshKeyedString(types.StringValue(""), nil); !got.Equal(types.StringValue("")) {
		t.Errorf(`a configured "" must be kept when the service holds none, got %v`, got)
	}
	if got := refreshKeyedString(types.StringValue("x"), ""); !got.IsNull() {
		t.Errorf("a payload cleared outside Terraform must read as null, got %v", got)
	}
}
