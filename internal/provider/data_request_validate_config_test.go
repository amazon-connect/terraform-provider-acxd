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

// Terraform-free guards for ValidateConfig. The end-to-end tests in
// data_request_unknown_typed_e2e_test.go need a terraform binary, which the CI test job does not
// install, so these call ValidateConfig directly with hand-built configuration values.

func drConfigWith(t *testing.T, webhook func(tftypes.Object) tftypes.Value, extra ...map[string]tftypes.Value) tfsdk.Config {
	t.Helper()
	ctx := context.Background()
	r := &dataRequestResource{}
	var sresp resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &sresp)
	objT := sresp.Schema.Type().TerraformType(ctx).(tftypes.Object)
	vals := map[string]tftypes.Value{}
	for name, at := range objT.AttributeTypes {
		vals[name] = tftypes.NewValue(at, nil)
	}
	vals["data_request_id"] = tftypes.NewValue(tftypes.String, "zzunit")
	vals["type"] = tftypes.NewValue(tftypes.String, "object")
	vals["webhook"] = webhook(objT.AttributeTypes["webhook"].(tftypes.Object))
	for _, e := range extra {
		for k, v := range e {
			vals[k] = v
		}
	}
	return tfsdk.Config{Schema: sresp.Schema, Raw: tftypes.NewValue(objT, vals)}
}

func webhookWith(wt tftypes.Object, set map[string]tftypes.Value) tftypes.Value {
	vals := map[string]tftypes.Value{}
	for name, at := range wt.AttributeTypes {
		vals[name] = tftypes.NewValue(at, nil)
	}
	for k, v := range set {
		vals[k] = v
	}
	return tftypes.NewValue(wt, vals)
}

func runValidate(t *testing.T, cfg tfsdk.Config) string {
	t.Helper()
	var resp resource.ValidateConfigResponse
	(&dataRequestResource{}).ValidateConfig(context.Background(), resource.ValidateConfigRequest{Config: cfg}, &resp)
	var b strings.Builder
	for _, d := range resp.Diagnostics {
		b.WriteString(d.Summary() + ": " + d.Detail() + "\n")
	}
	return b.String()
}

func TestDataRequestValidateConfig_UnknownFlowModule(t *testing.T) {
	cfg := drConfigWith(t, func(wt tftypes.Object) tftypes.Value {
		fmT := wt.AttributeTypes["flow_module"]
		return webhookWith(wt, map[string]tftypes.Value{
			"implementation": tftypes.NewValue(tftypes.String, "flow-module"),
			"flow_module":    tftypes.NewValue(fmT, tftypes.UnknownValue),
		})
	})
	if got := runValidate(t, cfg); got != "" {
		t.Fatalf("unknown flow_module must validate clean, got:\n%s", got)
	}
}

func TestDataRequestValidateConfig_KnownHeaderBesideUnknownLeaf(t *testing.T) {
	cfg := drConfigWith(t, func(wt tftypes.Object) tftypes.Value {
		hT := wt.AttributeTypes["headers"].(tftypes.List)
		eT := hT.ElementType.(tftypes.Object)
		h := map[string]tftypes.Value{}
		for name, at := range eT.AttributeTypes {
			h[name] = tftypes.NewValue(at, nil)
		}
		h["key"] = tftypes.NewValue(tftypes.String, "x-a")
		h["value"] = tftypes.NewValue(tftypes.String, "v")
		h["value_wo"] = tftypes.NewValue(tftypes.String, "w")
		return webhookWith(wt, map[string]tftypes.Value{
			"implementation": tftypes.NewValue(tftypes.String, "external"),
			"url":            tftypes.NewValue(tftypes.String, tftypes.UnknownValue),
			"headers":        tftypes.NewValue(hT, []tftypes.Value{tftypes.NewValue(eT, h)}),
		})
	})
	if got := runValidate(t, cfg); !strings.Contains(got, "set exactly one of") {
		t.Fatalf("known header defect beside an unknown url must still fail at plan, got:\n%s", got)
	}
}

func TestDataRequestValidateConfig_WholeUnknownWebhook(t *testing.T) {
	unknown := func(wt tftypes.Object) tftypes.Value { return tftypes.NewValue(wt, tftypes.UnknownValue) }
	if got := runValidate(t, drConfigWith(t, unknown)); got != "" {
		t.Fatalf("a whole unknown webhook must validate clean, got:\n%s", got)
	}
	// An unknown webhook beside a known webhook_json is not judged: the unknown can turn out null,
	// as `webhook = x == null ? null : {...}` from a module input does. A config that really sets
	// both is rejected at apply, by buildWebhookBody, before any request is sent.
	both := drConfigWith(t, unknown, map[string]tftypes.Value{
		"webhook_json": tftypes.NewValue(tftypes.String, `{"implementation":"external","url":"https://example.com/"}`),
	})
	if got := runValidate(t, both); strings.Contains(got, "two front doors") {
		t.Fatalf("an unknown webhook may still be null, so it must not be judged against webhook_json, got:\n%s", got)
	}
}
