// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// `terraform validate` calls ValidateConfig with every value from a variable or module input
// unknown, and a module routinely writes `x = cond ? null : {...}` for one of two exclusive
// attributes. Both sides are then unknown, and either may turn out null, so an exactly-one check must
// wait. A plan-based test cannot catch this: by the time the plan validates, the values are known.
// These call ValidateConfig directly with the values unknown, and with known values to show each rule
// is still enforced.

type unknownMarker struct{}

var unknown = unknownMarker{}

// validateDiags runs a resource's ValidateConfig with every attribute null except those in set. A set
// value is a tftypes.Value, or `unknown` for an unknown of the attribute's own type.
func validateDiags(t *testing.T, r resource.ResourceWithValidateConfig, set map[string]any) string {
	t.Helper()
	ctx := context.Background()
	var sresp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sresp)
	objT := sresp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	vals := map[string]tftypes.Value{}
	for name, at := range objT.AttributeTypes {
		vals[name] = tftypes.NewValue(at, nil)
	}
	for k, v := range set {
		at, ok := objT.AttributeTypes[k]
		if !ok {
			t.Fatalf("no attribute %q", k)
		}
		switch v := v.(type) {
		case unknownMarker:
			vals[k] = tftypes.NewValue(at, tftypes.UnknownValue)
		case tftypes.Value:
			vals[k] = v
		default:
			t.Fatalf("bad value for %q: %T", k, v)
		}
	}
	var resp resource.ValidateConfigResponse
	r.ValidateConfig(ctx, resource.ValidateConfigRequest{
		Config: tfsdk.Config{Schema: sresp.Schema, Raw: tftypes.NewValue(objT, vals)},
	}, &resp)
	var b strings.Builder
	for _, d := range resp.Diagnostics.Errors() {
		b.WriteString(d.Summary() + ": " + d.Detail() + "\n")
	}
	return b.String()
}

func str(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }

func TestExactlyOneChecksWaitForUnknownValues(t *testing.T) {
	cases := []struct {
		name string
		r    resource.ResourceWithValidateConfig
		set  map[string]any
	}{
		{"data_request webhook and webhook_json both unknown", &dataRequestResource{},
			map[string]any{"data_request_id": str("zzunit"), "webhook": unknown, "webhook_json": unknown}},
		{"data_request webhook unknown, webhook_json set", &dataRequestResource{},
			map[string]any{"data_request_id": str("zzunit"), "webhook": unknown, "webhook_json": str(`{"implementation":"external"}`)}},
		{"application settings and settings_json both unknown", &applicationResource{},
			map[string]any{"name": str("zzunit"), "settings": unknown, "settings_json": unknown}},
		{"programmatic_user account_role and workspace_roles both unknown", &programmaticUserResource{},
			map[string]any{"name": str("zzunit"), "account_role": unknown, "workspace_roles": unknown}},
		{"secret value and value_wo both unknown", &secretResource{},
			map[string]any{"name": str("zzunit"), "value": unknown, "value_wo": unknown}},
		{"context_variable fields_json and the typed attributes unknown", &contextAttributeResource{},
			map[string]any{"name": str("zzunit"), "fields_json": unknown, "disallow_external_modification": unknown}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := validateDiags(t, c.r, c.set); got != "" {
				t.Fatalf("an exactly-one check judged unknown values:\n%s", got)
			}
		})
	}
}

func TestExactlyOneChecksStillRunOnKnownValues(t *testing.T) {
	cases := []struct {
		name string
		r    resource.ResourceWithValidateConfig
		set  map[string]any
		want string
	}{
		{"data_request with neither", &dataRequestResource{},
			map[string]any{"data_request_id": str("zzunit")}, "one of `webhook` or `webhook_json` must be set"},
		{"application with neither", &applicationResource{},
			map[string]any{"name": str("zzunit")}, "settings"},
		{"programmatic_user with neither", &programmaticUserResource{},
			map[string]any{"name": str("zzunit")}, "one of account_role or workspace_roles is required"},
		{"secret with neither", &secretResource{},
			map[string]any{"name": str("zzunit")}, "must be set"},
		{"secret with both", &secretResource{},
			map[string]any{"name": str("zzunit"), "value": str("a"), "value_wo": str("b")}, "set exactly one of"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := validateDiags(t, c.r, c.set); !strings.Contains(got, c.want) {
				t.Fatalf("want an error containing %q, got:\n%s", c.want, got)
			}
		})
	}
}

// A header whose value and value_wo are both unknown is not judged either.
func TestDataRequestHeaderPairWaitsForUnknownValues(t *testing.T) {
	cfg := drConfigWith(t, func(wt tftypes.Object) tftypes.Value {
		hT := wt.AttributeTypes["headers"].(tftypes.List)
		eT := hT.ElementType.(tftypes.Object)
		h := map[string]tftypes.Value{}
		for name, at := range eT.AttributeTypes {
			h[name] = tftypes.NewValue(at, nil)
		}
		h["key"] = str("x-a")
		h["value"] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
		h["value_wo"] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
		return webhookWith(wt, map[string]tftypes.Value{
			"implementation": str("external"),
			"url":            str("https://example.com/"),
			"headers":        tftypes.NewValue(hT, []tftypes.Value{tftypes.NewValue(eT, h)}),
		})
	})
	if got := runValidate(t, cfg); strings.Contains(got, "value_wo") {
		t.Fatalf("a header with value and value_wo both unknown was judged:\n%s", got)
	}
}
