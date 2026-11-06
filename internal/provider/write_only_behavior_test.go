// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestWriteOnlyPairError(t *testing.T) {
	cases := []struct {
		name                          string
		value, valueWO, version       bool
		wantErr, wantMentionInMessage string
	}{
		{name: "value only", value: true},
		{name: "value_wo only", valueWO: true},
		{name: "value_wo with version", valueWO: true, version: true},
		{name: "both", value: true, valueWO: true, wantErr: "not both", wantMentionInMessage: "x.value_wo"},
		{name: "neither", wantErr: "must be set", wantMentionInMessage: "x.value"},
		{name: "version without value_wo", value: true, version: true, wantErr: "only applies", wantMentionInMessage: "x.value_wo_version"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := writeOnlyPairError("x.", c.value, c.valueWO, c.version)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) || !strings.Contains(err.Error(), c.wantMentionInMessage) {
				t.Fatalf("want an error containing %q and %q, got %v", c.wantErr, c.wantMentionInMessage, err)
			}
		})
	}
}

// The write-only value is what reaches the API when it is set; `value` is the fallback.
func TestSecretBodyPrefersWriteOnlyValue(t *testing.T) {
	m := secretModel{Name: types.StringValue("n"), Value: types.StringNull(), ValueWO: types.StringValue("from-config")}
	if got := m.body()["secretValue"]; got != "from-config" {
		t.Fatalf("secretValue = %v, want the write-only value", got)
	}
	m = secretModel{Name: types.StringValue("n"), Value: types.StringValue("legacy"), ValueWO: types.StringNull()}
	if got := m.body()["secretValue"]; got != "legacy" {
		t.Fatalf("secretValue = %v, want `value` when value_wo is unset", got)
	}
}

func TestWebhookHeadersPreferWriteOnlyValue(t *testing.T) {
	hs := []webhookHeaderModel{
		{Key: types.StringValue("a"), Value: types.StringValue("plain")},
		{Key: types.StringValue("b"), Value: types.StringNull(), ValueWO: types.StringValue("wo")},
	}
	out := webhookHeadersToAPI(hs)
	if v := out[0].(map[string]any)["value"]; v != "plain" {
		t.Fatalf("header a value = %v, want plain", v)
	}
	if v := out[1].(map[string]any)["value"]; v != "wo" {
		t.Fatalf("header b value = %v, want the write-only value", v)
	}
}

// Plan carries write-only values as null; withWriteOnlyFrom must bring them in from config by
// position for top-level headers and by environment name then position, and clearWriteOnly must
// take them all out again before the model is written to state.
func TestWebhookWriteOnlyOverlayAndClear(t *testing.T) {
	hdr := func(key string, wo types.String) webhookHeaderModel {
		return webhookHeaderModel{Key: types.StringValue(key), Value: types.StringNull(), ValueWO: wo}
	}
	plan := &webhookModel{
		Headers: []webhookHeaderModel{hdr("top", types.StringNull())},
		Environments: map[string]webhookEnvironmentModel{
			"production":  {Headers: []webhookHeaderModel{hdr("p0", types.StringNull()), hdr("p1", types.StringNull())}},
			"development": {Headers: []webhookHeaderModel{hdr("d0", types.StringNull())}},
		},
	}
	cfg := &webhookModel{
		Headers: []webhookHeaderModel{hdr("top", types.StringValue("wo-top"))},
		Environments: map[string]webhookEnvironmentModel{
			"production":  {Headers: []webhookHeaderModel{hdr("p0", types.StringValue("wo-p0")), hdr("p1", types.StringValue("wo-p1"))}},
			"development": {Headers: []webhookHeaderModel{hdr("d0", types.StringValue("wo-d0"))}},
		},
	}
	plan.withWriteOnlyFrom(cfg)
	body, err := (&webhookModel{
		Implementation: types.StringValue("external"),
		Headers:        plan.Headers,
		Environments:   plan.Environments,
	}).toAPI()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"wo-top", "wo-p0", "wo-p1", "wo-d0"} {
		if !strings.Contains(stringify(body), want) {
			t.Errorf("request body is missing write-only header value %q: %s", want, stringify(body))
		}
	}

	plan.clearWriteOnly()
	all := append([]webhookHeaderModel{}, plan.Headers...)
	for _, env := range plan.Environments {
		all = append(all, env.Headers...)
	}
	for _, h := range all {
		if !h.ValueWO.IsNull() {
			t.Errorf("header %s still carries a write-only value after clearWriteOnly", h.Key.ValueString())
		}
	}
}

func TestWebhookHeaderValueErrorsNameTheHeader(t *testing.T) {
	w := &webhookModel{
		Headers: []webhookHeaderModel{{Key: types.StringValue("ok"), Value: types.StringValue("v")}},
		Environments: map[string]webhookEnvironmentModel{
			"production": {Headers: []webhookHeaderModel{{Key: types.StringValue("both"), Value: types.StringValue("v"), ValueWO: types.StringValue("w")}}},
		},
	}
	errs := w.headerValueErrors()
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), `webhook.environments["production"].headers[0].value_wo`) {
		t.Fatalf("want one error naming the production header, got %v", errs)
	}
	if (*webhookModel)(nil).headerValueErrors() != nil {
		t.Fatal("a nil webhook block has no header errors")
	}
}

func stringify(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
