// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// The service fails every translation write for a slot type stored without a main language (measured
// 2026-12-18, fixed by setting one, 2026-12-20). acxd_translation must refuse such a write with the fix,
// and let one through once the slot type has a main language.
func TestTranslationPreflight_SlotTypeNeedsAMainLanguage(t *testing.T) {
	for _, tc := range []struct {
		name, slotBody string
		wantError      bool
	}{
		{"no main language", `{"slotTypeId":"zzSlot","values":[{"value":"Auto","valueId":"a"}]}`, true},
		{"en-US", `{"slotTypeId":"zzSlot","mainLanguageCode":"en-US","values":[{"value":"Auto","valueId":"a"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("content-type", "application/json")
				switch r.URL.Path {
				case "/sdk/slot-types/zzSlot":
					_, _ = w.Write([]byte(tc.slotBody))
				case "/sdk/languages":
					_, _ = w.Write([]byte(`{"languageCodes":["en-US","es-US"]}`))
				default:
					_, _ = w.Write([]byte(`{}`))
				}
			}))
			defer srv.Close()
			c, err := client.New(client.Config{Endpoint: srv.URL, APIToken: "fake", WorkspaceID: "w"})
			if err != nil {
				t.Fatal(err)
			}
			m := &translationModel{ResourceType: types.StringValue("slotType"), ResourceIdentifier: types.StringValue("zzSlot"), LanguageCode: types.StringValue("es-US")}
			content := []any{map[string]any{"valueId": "a", "value": "Coche"}}
			var diags diag.Diagnostics
			(&translationResource{c: c}).preflight(t.Context(), c, m, content, &diags)
			got := ""
			for _, d := range diags.Errors() {
				got += d.Summary() + ": " + d.Detail() + "\n"
			}
			if tc.wantError != strings.Contains(got, "Slot type has no main language") {
				t.Fatalf("want error=%v, got:\n%s", tc.wantError, got)
			}
			if tc.wantError && !strings.Contains(got, "main_language_code") {
				t.Errorf("the error must name the fix:\n%s", got)
			}
		})
	}
}

// main_language_code defaults to en-US on create only: an existing slot type keeps its value, including
// none, so upgrading the provider plans no change on slot types created before it.
func TestDefaultOnCreate(t *testing.T) {
	s := schemaOf(t, NewSlotTypeResource())
	typ := s.Type().TerraformType(t.Context())
	run := func(state tftypes.Value, config types.String) types.String {
		req := planmodifier.StringRequest{State: tfsdk.State{Schema: s, Raw: state}, ConfigValue: config, PlanValue: types.StringUnknown()}
		resp := &planmodifier.StringResponse{PlanValue: req.PlanValue}
		defaultOnCreate("en-US").PlanModifyString(t.Context(), req, resp)
		return resp.PlanValue
	}
	if got := run(tftypes.NewValue(typ, nil), types.StringNull()); got.ValueString() != "en-US" {
		t.Errorf("create with no config: plan %v, want en-US", got)
	}
	if got := run(tftypes.NewValue(typ, nil), types.StringValue("fr-CA")); !got.IsUnknown() {
		t.Errorf("create with a configured value must leave the plan to the config, got %v", got)
	}
	existing := objectOf(t, s, map[string]tftypes.Value{"slot_type_id": tfString("zzSlot")})
	if got := run(existing, types.StringNull()); !got.IsUnknown() {
		t.Errorf("an existing slot type must not get the default, got %v", got)
	}
}
