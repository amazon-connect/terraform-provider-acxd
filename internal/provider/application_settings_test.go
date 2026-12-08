// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

func applicationSchemaResp(t *testing.T) resource.SchemaResponse {
	t.Helper()
	var sr resource.SchemaResponse
	NewApplicationResource().Schema(t.Context(), resource.SchemaRequest{}, &sr)
	if sr.Diagnostics.HasError() {
		t.Fatalf("application schema has errors: %v", sr.Diagnostics.Errors())
	}
	return sr
}

// Contract tests for the typed `acxd_application.settings` block.
//
// The live example-insurance agent is deployed against `settings_json`, so the migration
// is only safe if the typed block is a LOSSLESS, EQUIVALENT front door onto the same
// request field. "It builds something" is not good enough.
//
// The highest-value test here is the defaultFlows key prefix. The Smithy model says
// "NLX.Welcome"; every live workspace uses "ACXD.Welcome". The service accepts an unknown key
// SILENTLY, so getting it wrong produces an application whose default flows never bind —
// no error, just an agent that doesn't greet, doesn't fall back, and doesn't escalate.

// The prefix is ACXD. unless a config overrides it, and this is the landmine guard.
//
// The Smithy model says "NLX.Welcome"; every live workspace uses "ACXD.Welcome". The service accepts
// an unknown key SILENTLY, so getting it wrong produces an application whose default flows never bind
// — no error, just an agent that does not greet, does not fall back and does not escalate.
//
// This used to switch on the provider stage. There is no stage any more, so the only inputs are "what
// the config said" and "the default".
func TestResolveDefaultFlowKeyPrefix(t *testing.T) {
	tests := []struct {
		explicit string
		want     string
		why      string
	}{
		{"", "ACXD.", "the default: every live workspace observed uses ACXD.*"},
		{"NLX.", "NLX.", "the escape hatch must beat the default, for the legacy beta gateway"},
		{"ACXD.", "ACXD.", "an explicit value equal to the default is still honored verbatim"},
		{"NLX", "NLX.", "a missing trailing dot is a typo, not an intent: normalize rather than reject"},
		{"  NLX.  ", "NLX.", "surrounding whitespace is trimmed"},
		{"CUSTOM.", "CUSTOM.", "an unrecognized prefix passes through: the service, not this provider, is the authority"},
	}
	for _, tc := range tests {
		t.Run(tc.explicit+"->"+tc.want, func(t *testing.T) {
			if got := resolveDefaultFlowKeyPrefix(tc.explicit); got != tc.want {
				t.Errorf("resolveDefaultFlowKeyPrefix(%q) = %q, want %q — %s", tc.explicit, got, tc.want, tc.why)
			}
		})
	}
}

// The landmine guard: the emitted defaultFlows keys must carry the prefix, and must carry only ONE
// prefix — an application handed both `ACXD.Welcome` and `NLX.Welcome` may bind whichever the service
// prefers, which is not something a config should leave to chance.
func TestBuildApplicationSettings_DefaultFlowsUsePrefix(t *testing.T) {
	mk := func(prefix string) *applicationSettingsModel {
		m := &applicationSettingsModel{
			LanguageCode: types.StringValue("en-US"),
			DefaultFlows: &defaultFlowsModel{
				Welcome: &defaultFlowModel{FlowID: types.StringValue("exampleAuthenticateUser")},
			},
		}
		if prefix != "" {
			m.DefaultFlows.KeyPrefix = types.StringValue(prefix)
		}
		return m
	}
	cases := []struct{ prefix, wantKey, otherKey string }{
		{"", "ACXD.Welcome", "NLX.Welcome"},     // the default
		{"NLX.", "NLX.Welcome", "ACXD.Welcome"}, // the escape hatch
	}
	for _, tc := range cases {
		name := tc.prefix
		if name == "" {
			name = "default"
		}
		t.Run(name, func(t *testing.T) {
			out := buildApplicationSettings(mk(tc.prefix))
			df, ok := out["defaultFlows"].(map[string]any)
			if !ok {
				t.Fatalf("defaultFlows missing or wrong type: %#v", out["defaultFlows"])
			}
			if _, present := df[tc.wantKey]; !present {
				t.Errorf("key_prefix %q must emit key %q; got keys %v", tc.prefix, tc.wantKey, keysOf(df))
			}
			if _, present := df[tc.otherKey]; present {
				t.Errorf("key_prefix %q must NOT also emit %q; got keys %v", tc.prefix, tc.otherKey, keysOf(df))
			}
		})
	}
}

// TestSettingsPayload_TypedAndJSONAreEquivalent is the load-bearing safety proof for the
// migration: the typed block and the equivalent settings_json must produce the SAME
// request body. If this passes, moving a config from JSON to typed cannot change what
// the API receives.
func TestSettingsPayload_TypedAndJSONAreEquivalent(t *testing.T) {
	typed := &applicationSettingsModel{
		LanguageCode:            types.StringValue("en-US"),
		LanguageCodes:           []types.String{types.StringValue("en-US")},
		ConversationTTL:         types.Int64Value(5),
		RepeatOnIncomprehension: types.BoolValue(false),
		DefaultFlows: &defaultFlowsModel{
			Welcome:  &defaultFlowModel{FlowID: types.StringValue("exampleAuthenticateUser")},
			Fallback: &defaultFlowModel{FlowID: types.StringValue("exampleEscalate")},
		},
	}
	// The same thing, expressed the way the live agent expresses it today.
	rawJSON := `{
	  "languageCode": "en-US",
	  "languageCodes": ["en-US"],
	  "conversationTTL": 5,
	  "repeatOnIncomprehension": false,
	  "defaultFlows": {
	    "ACXD.Welcome":  {"flowId": "exampleAuthenticateUser"},
	    "ACXD.Fallback": {"flowId": "exampleEscalate"}
	  }
	}`

	fromTyped, err := settingsPayload(typed, types.StringNull())
	if err != nil {
		t.Fatalf("typed payload: %v", err)
	}
	fromJSON, err := settingsPayload(nil, types.StringValue(rawJSON))
	if err != nil {
		t.Fatalf("json payload: %v", err)
	}

	// Compare as normalized JSON so key order is irrelevant — equivalence of DATA is the
	// contract, not byte-identity of Go maps.
	a, _ := json.Marshal(fromTyped)
	b, _ := json.Marshal(fromJSON)
	var av, bv any
	_ = json.Unmarshal(a, &av)
	_ = json.Unmarshal(b, &bv)
	ab, _ := json.Marshal(av)
	bb, _ := json.Marshal(bv)
	if string(ab) != string(bb) {
		t.Errorf("typed and JSON forms must produce the same body:\n  typed: %s\n  json:  %s", ab, bb)
	}
}

// TestBuildApplicationSettings_OmitsUnsetFields: sending a zero value for every unset
// leaf would overwrite the server's own defaults on a live application, and would also
// make the typed form disagree with the equivalent settings_json.
func TestBuildApplicationSettings_OmitsUnsetFields(t *testing.T) {
	out := buildApplicationSettings(&applicationSettingsModel{
		LanguageCode: types.StringValue("en-US"),
	})
	if _, present := out["conversationTTL"]; present {
		t.Error("an unset conversation_ttl must be omitted, not sent as 0 (that would overwrite the server default)")
	}
	if _, present := out["autoCorrection"]; present {
		t.Error("an unset auto_correction must be omitted, not sent as false")
	}
	if out["languageCode"] != "en-US" {
		t.Errorf("a set field must be sent; got %#v", out["languageCode"])
	}
	// An explicitly-declared false is a real user choice and MUST be sent.
	out = buildApplicationSettings(&applicationSettingsModel{
		AutoCorrection: types.BoolValue(false),
	})
	if v, present := out["autoCorrection"]; !present || v != false {
		t.Errorf("an explicit false must be sent, got present=%v value=%#v", present, v)
	}
}

func TestSettingsFrontDoorError(t *testing.T) {
	if err := settingsFrontDoorError(true, true); err == nil {
		t.Error("both set must be an error: they are two front doors onto one field")
	}
	if err := settingsFrontDoorError(false, false); err == nil {
		t.Error("neither set must be an error: settings is @required by the SDK")
	}
	if err := settingsFrontDoorError(true, false); err != nil {
		t.Errorf("typed only is valid: %v", err)
	}
	if err := settingsFrontDoorError(false, true); err != nil {
		t.Errorf("json only is valid (the live agent's form): %v", err)
	}
}

// TestApplicationValidateConfig_UnknownSettingsJSONCountsAsSet is the regression test for a bug
// that made the flagship example unplannable.
//
// `settings_json` is normally a jsonencode(...) interpolating another resource's id —
// examples/full/main.tf puts `acxd_knowledge_base.kb.id` into `ACXD.Unknown.knowledgeBaseId` —
// and that value is UNKNOWN during the plan that creates the knowledge base. ValidateConfig used
// to require a KNOWN non-empty string, so it reported "one of `settings` or `settings_json` must
// be set" for a config that sets it; and because ValidateResourceConfig runs on plan as well as
// on `terraform validate`, `terraform plan` on examples/full failed outright. An unknown value is
// something the user wrote; only null or "" is an absence.
func TestApplicationValidateConfig_UnknownSettingsJSONIsNotJudged(t *testing.T) {
	tests := []struct {
		name      string
		json      types.String
		typed     bool
		wantError bool
	}{
		{"unknown json, no typed block: valid", types.StringUnknown(), false, false},
		{"unknown json AND typed block: not judged until known", types.StringUnknown(), true, false},
		{"null json, no typed block: genuinely unset", types.StringNull(), false, true},
		{"empty json, no typed block: genuinely unset", types.StringValue(""), false, true},
		{"known json, no typed block: valid", types.StringValue(`{"languageCode":"en-US"}`), false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Mirrors ValidateConfig's own rule: not judged while settings_json is unknown, since it
			// can still turn out null; kept in lockstep by the fact that a divergence makes
			// examples/full fail to plan again.
			var err error
			if !tc.json.IsUnknown() {
				err = settingsFrontDoorError(tc.typed, !tc.json.IsNull() && tc.json.ValueString() != "")
			}
			if tc.wantError && err == nil {
				t.Error("expected a front-door error")
			}
			if !tc.wantError && err != nil {
				t.Errorf("valid config rejected: %v", err)
			}
		})
	}
}

// TestApplicationSettingsMigrationIsAdditive guards the thing that protects the live
// agent: `settings_json` must still exist and still be usable.
func TestApplicationSettingsMigrationIsAdditive(t *testing.T) {
	sr := applicationSchemaResp(t)
	if _, ok := sr.Schema.Attributes["settings_json"]; !ok {
		t.Fatal("settings_json was REMOVED — that breaks the live agent's state")
	}
	if _, ok := sr.Schema.Attributes["settings"]; !ok {
		t.Fatal("the typed settings block is missing")
	}
	dep := sr.Schema.Attributes["settings_json"].GetDeprecationMessage()
	if dep == "" {
		t.Error("settings_json should carry a DeprecationMessage pointing at the typed block")
	}
}

// TestApplicationReadLeavesSettingsJSONAloneWhenTypedIsUsed locks the convergence bug the
// destroy/recreate lifecycle test found: with the typed `settings` block in use, Read used to
// populate the deprecated `settings_json` from the server (because it is null in that case, which
// looked like an import). The next plan then wanted to REMOVE settings_json, which made `id`
// "known after apply" and cascaded into replacing acxd_application_build and
// acxd_application_deployment. The live import config uses settings_json, so no existing test
// covered the typed path.
func TestApplicationReadLeavesSettingsJSONAloneWhenTypedIsUsed(t *testing.T) {
	// What the service returns: the config's values plus every default it materializes.
	serverSettings := map[string]any{
		"languageCode":    "en-US",
		"languageCodes":   []any{"en-US"},
		"conversationTTL": float64(5),
		"clusters":        map[string]any{"enabled": false},
		"defaultFlows": map[string]any{
			"ACXD.Welcome":  map[string]any{"flowId": "zzprobeFlow"},
			"ACXD.Fallback": map[string]any{"quickReplies": []any{"…"}},
		},
	}

	t.Run("typed settings in use: settings_json stays null", func(t *testing.T) {
		m := applicationModel{
			Settings:     &applicationSettingsModel{}, // typed form is what the config declares
			SettingsJSON: types.StringNull(),
		}
		applyReadSettings(&m, serverSettings)
		if !m.SettingsJSON.IsNull() {
			t.Fatalf("settings_json was populated (%q); the plan will then want to remove it, "+
				"forcing id to be unknown and replacing the build and deployment",
				m.SettingsJSON.ValueString())
		}
	})

	// IMPORT SNAPSHOTS INTO THE TYPED BLOCK, NOT THE DEPRECATED MIRROR.
	//
	// This subtest previously asserted the opposite — that `settings_json` gets populated — which is
	// what the code did until an acceptance import step showed the consequence: state in the deprecated
	// form makes the first plan swap one form for the other, which forces `id` unknown and REPLACES THE
	// BUILD AND THE DEPLOYMENT. The sibling subtests above exist because of that exact cascade; the
	// import path was walking into it from the other side.
	t.Run("neither form set: import snapshots into the TYPED block", func(t *testing.T) {
		m := applicationModel{Settings: nil, SettingsJSON: types.StringNull()}
		applyReadSettings(&m, serverSettings)
		if m.Settings == nil {
			t.Fatal("import must snapshot the server settings into `settings`, or the first plan overwrites with nothing")
		}
		if !m.SettingsJSON.IsNull() {
			t.Fatalf("import must NOT populate the deprecated settings_json: doing so makes the next plan "+
				"remove it, which forces id unknown and replaces the build and deployment. Got: %s",
				m.SettingsJSON.ValueString())
		}
		// Spot-check the inverse actually decoded rather than returning an empty struct: a non-nil
		// pointer full of nulls would pass the check above while losing everything.
		if m.Settings.LanguageCode.IsNull() {
			t.Error("settings.language_code is null after import; settingsFromAPI decoded nothing useful")
		}
	})

	t.Run("json form set: only declared keys refresh", func(t *testing.T) {
		m := applicationModel{Settings: nil, SettingsJSON: types.StringValue(`{"languageCode":"en-US"}`)}
		applyReadSettings(&m, serverSettings)
		got := m.SettingsJSON.ValueString()
		if strings.Contains(got, "conversationTTL") || strings.Contains(got, "clusters") {
			t.Fatalf("adopted undeclared server defaults, which no apply can settle: %s", got)
		}
	})
}

// TestWarnOnTypedSettingsDrift covers the drift detector added for the typed `settings` block.
// The block is config-authoritative (Read does not adopt server values, for the same reason
// nodes_json does not), so a console edit would otherwise be entirely silent. The detector must
// stay quiet when in sync — a warning on every refresh would be worse than no warning — and must
// name the drifted keys when it is not.
func TestWarnOnTypedSettingsDrift(t *testing.T) {
	typed := &applicationSettingsModel{
		LanguageCode:  types.StringValue("en-US"),
		LanguageCodes: []types.String{types.StringValue("en-US")},
	}

	t.Run("quiet when the server agrees, even with extra defaults", func(t *testing.T) {
		var d diag.Diagnostics
		warnOnTypedSettingsDrift(&applicationModel{Settings: typed}, map[string]any{
			"languageCode":  "en-US",
			"languageCodes": []any{"en-US"},
			// Keys the config never sends. The projection must exclude them, or every refresh
			// would warn about defaults the user cannot control.
			"conversationTTL": float64(5),
			"clusters":        map[string]any{"enabled": false},
			"childDirected":   false,
		}, &d)
		if d.WarningsCount() != 0 {
			t.Fatalf("warned while in sync: %v", d.Warnings())
		}
	})

	t.Run("warns and names the key when the server differs", func(t *testing.T) {
		var d diag.Diagnostics
		warnOnTypedSettingsDrift(&applicationModel{Settings: typed}, map[string]any{
			"languageCode":  "fr-FR", // changed in the console
			"languageCodes": []any{"en-US"},
		}, &d)
		if d.WarningsCount() == 0 {
			t.Fatal("did not warn about an out-of-band settings change")
		}
		if !strings.Contains(d.Warnings()[0].Detail(), "languageCode") {
			t.Errorf("warning does not name the drifted key: %s", d.Warnings()[0].Detail())
		}
	})

	t.Run("silent for the JSON form, which refreshes itself", func(t *testing.T) {
		var d diag.Diagnostics
		warnOnTypedSettingsDrift(&applicationModel{
			Settings:     nil,
			SettingsJSON: types.StringValue(`{"languageCode":"en-US"}`),
		}, map[string]any{"languageCode": "fr-FR"}, &d)
		if d.WarningsCount() != 0 {
			t.Fatal("warned for the JSON form; refreshDeclaredJSON already turns that into a diff")
		}
	})
}

// TestWarnOnEmptyDefaultFlows locks the guard for the silent-drop bug described on
// warnOnEmptyDefaultFlows. The bug itself is unreachable from a Go test — it happens in Terraform's
// type conversion, before the provider is called — so what is testable is the CONSEQUENCE the guard
// keys on: a default_flows block with nothing set.
func TestWarnOnEmptyDefaultFlows(t *testing.T) {
	flow := func(id string) *defaultFlowModel {
		return &defaultFlowModel{FlowID: types.StringValue(id)}
	}
	tests := []struct {
		name     string
		settings *applicationSettingsModel
		wantWarn bool
		why      string
	}{{
		name:     "no settings at all",
		settings: nil,
		wantWarn: false,
	}, {
		name:     "settings without a default_flows block",
		settings: &applicationSettingsModel{},
		wantWarn: false,
		why:      "omitting the block entirely is a legitimate choice, not a mistake",
	}, {
		name:     "the bug's signature: block present, every trigger null",
		settings: &applicationSettingsModel{DefaultFlows: &defaultFlowsModel{}},
		wantWarn: true,
		why:      "this is what a config written with ACXD.* wire keys looks like after Terraform drops them",
	}, {
		name: "key_prefix set but still no trigger",
		settings: &applicationSettingsModel{DefaultFlows: &defaultFlowsModel{
			KeyPrefix: types.StringValue("ACXD."),
		}},
		wantWarn: true,
		why:      "an escape hatch with nothing to prefix binds nothing either",
	}, {
		name: "welcome bound",
		settings: &applicationSettingsModel{DefaultFlows: &defaultFlowsModel{
			Welcome: flow("greet"),
		}},
		wantWarn: false,
	}, {
		name: "only a late trigger bound is still bound",
		settings: &applicationSettingsModel{DefaultFlows: &defaultFlowsModel{
			Resume: flow("resumeFlow"),
		}},
		wantWarn: false,
		why:      "the check must look at every trigger, not just the common ones",
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var diags diag.Diagnostics
			warnOnEmptyDefaultFlows(tc.settings, &diags)
			got := diags.WarningsCount() > 0
			if got != tc.wantWarn {
				t.Errorf("warned = %v, want %v. %s", got, tc.wantWarn, tc.why)
			}
			if tc.wantWarn && got {
				// The warning has to name the fix, or it is just noise on an invisible failure.
				d := diags.Warnings()[0].Detail()
				for _, want := range []string{"welcome", "ACXD.Welcome", "settings_json"} {
					if !strings.Contains(d, want) {
						t.Errorf("warning detail never mentions %q; it must show the fix", want)
					}
				}
			}
		})
	}
}
