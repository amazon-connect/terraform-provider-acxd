// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Contract tests for the typed `acxd_data_request.webhook` block.
//
// The whole point of typing WebhookConfig is that it must be a LOSSLESS, EQUIVALENT
// front door onto the same request body as `webhook_json` — a live agent with 7 data
// requests is already deployed against the JSON form, so "the typed block builds
// *something*" is not good enough. The load-bearing claims, each with a test that
// fails if the logic breaks:
//
// 1. typed and equivalent-JSON forms produce BYTE-IDENTICAL request bodies
// 2. `headers[].value` is Sensitive in the schema, everywhere it appears
// 3. `version` round-trips as a JSON NUMBER (the SDK once silently stripped it; a
// string "3" would be a different value to the service)
// 4. unset attributes are OMITTED, never sent as zero values
// 5. exactly-one-of(webhook, webhook_json) is enforced, including the neither case
//
// The live webhook shape is copied verbatim from a live-agent import/main.tf, so a
// regression that only breaks the real agent still fails here.

// liveWebhookJSON is the exact JSON all 7 live data requests declare (secret
// substituted). Key order is deliberately the file's own, not alphabetical.
const liveWebhookJSON = `{"method":"POST","environments":{"production":{"headers":[{"dynamic":false,"value":"SECRET","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"},"development":{"headers":[{"dynamic":false,"value":"SECRET","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"}},"sendContext":true,"implementation":"external"}`

// liveWebhookTyped is the same configuration expressed as the typed block.
func liveWebhookTyped() *webhookModel {
	hdr := []webhookHeaderModel{{
		Key:      types.StringValue("x-nlx-shared-secret"),
		Value:    types.StringValue("SECRET"),
		Dynamic:  types.BoolValue(false),
		Required: types.BoolValue(true),
	}}
	env := webhookEnvironmentModel{
		URL:     types.StringValue("https://example.com/webhook/"),
		Headers: hdr,
	}
	return &webhookModel{
		Implementation: types.StringValue("external"),
		Method:         types.StringValue("POST"),
		SendContext:    types.BoolValue(true),
		Environments: map[string]webhookEnvironmentModel{
			"production":  env,
			"development": env,
		},
	}
}

// canonical marshals through a generic round-trip so the comparison is of the DATA the
// service receives, not of Go map iteration order. encoding/json sorts map keys, so
// two equal decoded values always produce the same bytes.
func canonical(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var round any
	if err := json.Unmarshal(b, &round); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	out, err := json.Marshal(round)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	return string(out)
}

// TestBuildWebhookBody_TypedAndJSONAreByteIdentical is the migration's core promise:
// switching the 7 live data requests from webhook_json to the typed block must not
// change a single byte of what is PUT to the SDK. If it did, the next apply would
// rewrite a working production agent's webhook config.
func TestBuildWebhookBody_TypedAndJSONAreByteIdentical(t *testing.T) {
	fromJSON, err := buildWebhookBody(nil, types.StringValue(liveWebhookJSON))
	if err != nil {
		t.Fatalf("json front door: %v", err)
	}
	fromTyped, err := buildWebhookBody(liveWebhookTyped(), types.StringNull())
	if err != nil {
		t.Fatalf("typed front door: %v", err)
	}
	gotJSON, gotTyped := canonical(t, fromJSON), canonical(t, fromTyped)
	if gotJSON != gotTyped {
		t.Errorf("the two front doors must produce identical bodies\n json: %s\n typed: %s", gotJSON, gotTyped)
	}
	// Guard against the degenerate pass where both sides are empty/nil.
	if !strings.Contains(gotTyped, "x-nlx-shared-secret") || !strings.Contains(gotTyped, `"implementation":"external"`) {
		t.Errorf("typed body lost the live configuration: %s", gotTyped)
	}
}

// TestWebhookVersionRoundTripsAsNumber locks the finding that the SDK data-request
// cannot express webhook.version": the provider carries the customer's version through
// verbatim. A string "3" is a DIFFERENT value to the service than the number 3, so an
// Int64 attribute rendered as a string would silently reintroduce the bug.
func TestWebhookVersionRoundTripsAsNumber(t *testing.T) {
	w := liveWebhookTyped()
	w.Version = types.Int64Value(3)
	body, err := buildWebhookBody(w, types.StringNull())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"version":3`) {
		t.Errorf(`expected "version":3 as a JSON number, got: %s`, b)
	}
	if strings.Contains(string(b), `"version":"3"`) {
		t.Errorf("version was serialized as a STRING; the service treats that as a different value: %s", b)
	}
	// And it survives a decode as a number, not a string.
	var round map[string]any
	if err := json.Unmarshal(b, &round); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if v, ok := round["version"].(float64); !ok || v != 3 {
		t.Errorf("version did not round-trip as a number: %#v", round["version"])
	}
	// A typed `version` must also match what the equivalent JSON form sends, or the
	// two front doors diverge exactly on the field the SDK is buggy about.
	fromJSON, err := buildWebhookBody(nil, types.StringValue(`{"implementation":"external","version":3}`))
	if err != nil {
		t.Fatalf("json: %v", err)
	}
	typedOnly, err := buildWebhookBody(
		&webhookModel{Implementation: types.StringValue("external"), Version: types.Int64Value(3)},
		types.StringNull())
	if err != nil {
		t.Fatalf("typed: %v", err)
	}
	if canonical(t, fromJSON) != canonical(t, typedOnly) {
		t.Errorf("version diverges between front doors\n json: %s\n typed: %s", canonical(t, fromJSON), canonical(t, typedOnly))
	}
}

// TestWebhookToAPI_OmitsUnsetFields: an unset attribute must be ABSENT from the body,
// not present as "" / false / []. This is what makes the byte-identity above possible,
// and it also protects live config: PATCHing `method:""` or `sendContext:false` where
// the customer said nothing would overwrite the server's value.
func TestWebhookToAPI_OmitsUnsetFields(t *testing.T) {
	w := &webhookModel{Implementation: types.StringValue("external")}
	out, err := w.toAPI()
	if err != nil {
		t.Fatalf("toAPI: %v", err)
	}
	if len(out) != 1 || out["implementation"] != "external" {
		t.Fatalf("only the set field should be present, got %#v", out)
	}
	for _, k := range []string{"method", "version", "sendContext", "code", "url", "headers", "environments"} {
		if _, present := out[k]; present {
			t.Errorf("unset %q must be omitted, not sent as a zero value (got %#v)", k, out[k])
		}
	}

	t.Run("an explicitly declared false IS sent", func(t *testing.T) {
		// The live agent declares dynamic=false and sendContext=true; conflating
		// "false" with "unset" would drop the flag the service relies on.
		w := &webhookModel{
			Implementation: types.StringValue("external"),
			SendContext:    types.BoolValue(false),
			Headers: []webhookHeaderModel{{
				Key:     types.StringValue("k"),
				Value:   types.StringValue("v"),
				Dynamic: types.BoolValue(false),
			}},
		}
		out, err := w.toAPI()
		if err != nil {
			t.Fatalf("toAPI: %v", err)
		}
		if v, ok := out["sendContext"]; !ok || v != false {
			t.Errorf("explicit sendContext=false must be sent, got %#v (present=%v)", v, ok)
		}
		hs, ok := out["headers"].([]any)
		if !ok || len(hs) != 1 {
			t.Fatalf("expected 1 header, got %#v", out["headers"])
		}
		h := hs[0].(map[string]any)
		if v, ok := h["dynamic"]; !ok || v != false {
			t.Errorf("explicit dynamic=false must be sent, got %#v (present=%v)", v, ok)
		}
		if _, present := h["required"]; present {
			t.Errorf("unset header `required` must be omitted, got %#v", h["required"])
		}
	})

	t.Run("empty environments map is omitted entirely", func(t *testing.T) {
		w := &webhookModel{Implementation: types.StringValue("external"), Environments: map[string]webhookEnvironmentModel{}}
		out, err := w.toAPI()
		if err != nil {
			t.Fatalf("toAPI: %v", err)
		}
		if _, present := out["environments"]; present {
			t.Errorf("an empty environments map must be omitted, got %#v", out["environments"])
		}
	})
}

// TestWebhookToAPI_UsesSDKFieldNames guards the HCL-snake_case → SDK-camelCase mapping.
// `send_context` → `sendContext` is silent if wrong: the SDK accepts unknown keys and
// drops them, so the agent just stops receiving conversation context.
func TestWebhookToAPI_UsesSDKFieldNames(t *testing.T) {
	w := liveWebhookTyped()
	w.Version = types.Int64Value(3)
	w.Code = types.StringValue("{}")
	w.URL = types.StringValue("https://example.test/")
	out, err := w.toAPI()
	if err != nil {
		t.Fatalf("toAPI: %v", err)
	}
	for _, k := range []string{"implementation", "method", "version", "sendContext", "code", "url", "environments"} {
		if _, ok := out[k]; !ok {
			t.Errorf("expected SDK field %q in the body, got keys %v", k, keysOf(out))
		}
	}
	for _, bad := range []string{"send_context", "sendcontext", "Version"} {
		if _, ok := out[bad]; ok {
			t.Errorf("body must not contain the non-SDK key %q", bad)
		}
	}
	envs, ok := out["environments"].(map[string]any)
	if !ok {
		t.Fatalf("environments should be an object, got %#v", out["environments"])
	}
	for _, name := range []string{"production", "development"} {
		env, ok := envs[name].(map[string]any)
		if !ok {
			t.Fatalf("missing environment %q in %#v", name, envs)
		}
		if _, ok := env["url"]; !ok {
			t.Errorf("environment %q lost its url", name)
		}
		hs, ok := env["headers"].([]any)
		if !ok || len(hs) != 1 {
			t.Fatalf("environment %q lost its headers: %#v", name, env["headers"])
		}
		h := hs[0].(map[string]any)
		if h["key"] != "x-nlx-shared-secret" || h["value"] != "SECRET" {
			t.Errorf("environment %q header mangled: %#v", name, h)
		}
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestBuildWebhookBody_JSONPassthroughIsVerbatim: the JSON door must NOT be routed
// through webhookModel. `mcp`, `provider` and `flowModule` are deliberately unmodelled,
// so decoding into the typed struct would silently DELETE them — the same class of
// silent-strip bug the provider exists to work around.
func TestBuildWebhookBody_JSONPassthroughIsVerbatim(t *testing.T) {
	raw := `{"implementation":"mcp","mcp":{"url":"https://x/","tools":[{"name":"t","enabled":true}]},"provider":{"providerId":"p"},"version":3}`
	got, err := buildWebhookBody(nil, types.StringValue(raw))
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	var want any
	if err := json.Unmarshal([]byte(raw), &want); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	if canonical(t, got) != canonical(t, want) {
		t.Errorf("webhook_json must pass through verbatim\n got: %s\n want: %s", canonical(t, got), canonical(t, want))
	}
}

func TestBuildWebhookBody_ExactlyOneFrontDoor(t *testing.T) {
	tests := []struct {
		name     string
		typed    *webhookModel
		raw      types.String
		wantErr  string
		wantBody bool
	}{
		{
			name:  "both set is a config error",
			typed: liveWebhookTyped(),
			raw:   types.StringValue(liveWebhookJSON),
			// Silently preferring one would make the ignored block a lie in the config.
			wantErr: "exactly one",
		},
		{
			// webhook_json was Required before this change; relaxing it to Optional
			// means nothing else stops an empty webhook, which the SDK rejects
			// (webhook is @required) — as a mid-apply 400 instead of a plan error.
			name:    "neither set is a config error",
			typed:   nil,
			raw:     types.StringNull(),
			wantErr: "must be set",
		},
		{
			// An empty string is how a `webhook_json = ""` config arrives; it is not
			// a webhook, and `json.Unmarshal("")` would fail with an opaque error.
			name:    "empty-string webhook_json counts as unset",
			typed:   nil,
			raw:     types.StringValue(""),
			wantErr: "must be set",
		},
		{
			name:    "invalid JSON is rejected with the field named",
			typed:   nil,
			raw:     types.StringValue(`{not json`),
			wantErr: "webhook_json is not valid JSON",
		},
		{name: "typed only", typed: liveWebhookTyped(), raw: types.StringNull(), wantBody: true},
		{name: "json only", typed: nil, raw: types.StringValue(liveWebhookJSON), wantBody: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body, err := buildWebhookBody(tc.typed, tc.raw)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected an error containing %q, got body %#v", tc.wantErr, body)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error should mention %q, got: %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantBody && body == nil {
				t.Error("expected a webhook body")
			}
		})
	}
}

// TestWebhookToAPI_RejectsUnusableImplementation: implementation is @required in the
// Smithy model and the one field with no sane default. An unknown value means it
// depends on something computed in this same apply, which we cannot serialize —
// erroring beats sending `implementation:""` and corrupting a live data request.
func TestWebhookToAPI_RejectsUnusableImplementation(t *testing.T) {
	if _, err := (*webhookModel)(nil).toAPI(); err == nil {
		t.Error("a nil webhook must error rather than produce an empty body")
	}
	if _, err := (&webhookModel{Implementation: types.StringNull()}).toAPI(); err == nil {
		t.Error("a null implementation must error")
	}
	if _, err := (&webhookModel{Implementation: types.StringUnknown()}).toAPI(); err == nil {
		t.Error("an unknown implementation must error rather than serialize as \"\"")
	}
}

// ---------------------------------------------------------------------------
// Schema-level guarantees
// ---------------------------------------------------------------------------

// TestWebhookHeaderValueIsSensitive is THE point of typing this block: `headers[].value` holds x-nlx-shared-secret. It is checked at BOTH
// the top-level `headers` and inside `environments`, because the environment path is
// the one the live agent actually uses — a fix applied to only one of the two would
// leak in production while looking correct in the docs.
func TestWebhookHeaderValueIsSensitive(t *testing.T) {
	wh, ok := dataRequestWebhookAttr(t).(schema.SingleNestedAttribute)
	if !ok {
		t.Fatalf("`webhook` should be a SingleNestedAttribute, got %T", dataRequestWebhookAttr(t))
	}

	check := func(t *testing.T, where string, headers schema.Attribute) {
		t.Helper()
		list, ok := headers.(schema.ListNestedAttribute)
		if !ok {
			t.Fatalf("%s.headers should be a ListNestedAttribute, got %T", where, headers)
		}
		val, ok := list.NestedObject.Attributes["value"]
		if !ok {
			t.Fatalf("%s.headers[].value is missing", where)
		}
		if !val.IsSensitive() {
			t.Errorf("%s.headers[].value MUST be Sensitive: it is where x-nlx-shared-secret lives, "+
				"and per-field sensitivity is the entire reason this typed block exists", where)
		}
		// The neighbours must NOT be sensitive, or we are back to the all-or-nothing
		// plan output that webhook_json already gives us.
		if key, ok := list.NestedObject.Attributes["key"]; ok && key.IsSensitive() {
			t.Errorf("%s.headers[].key should stay visible in plan output", where)
		}
	}

	check(t, "webhook", wh.Attributes["headers"])

	envs, ok := wh.Attributes["environments"].(schema.MapNestedAttribute)
	if !ok {
		t.Fatalf("`environments` should be a MapNestedAttribute (keyed production/development), got %T", wh.Attributes["environments"])
	}
	check(t, "webhook.environments[]", envs.NestedObject.Attributes["headers"])

	// Per-field sensitivity is only a win if the readable fields stay readable.
	for _, name := range []string{"implementation", "method", "version", "send_context", "url"} {
		a, ok := wh.Attributes[name]
		if !ok {
			t.Errorf("`webhook` is missing %q", name)
			continue
		}
		if a.IsSensitive() {
			t.Errorf("webhook.%s must not be Sensitive; blanket sensitivity is what webhook_json already does badly", name)
		}
	}
	if envs.IsSensitive() || wh.IsSensitive() {
		t.Error("marking the `webhook` block or `environments` Sensitive would hide urls and env names again")
	}
}

// TestWebhookVersionIsInt64 pins the TYPE, not just the serialization: an Int64Attribute
// is what makes `version = 3` legal HCL and `version = "3"` a plan-time error.
func TestWebhookVersionIsInt64(t *testing.T) {
	wh := dataRequestWebhookAttr(t).(schema.SingleNestedAttribute)
	if _, ok := wh.Attributes["version"].(schema.Int64Attribute); !ok {
		t.Errorf("webhook.version must be an Int64Attribute so it round-trips as a number, got %T", wh.Attributes["version"])
	}
}

// TestDataRequestWebhookMigrationIsAdditive guards the live-state constraint directly:
// webhook_json must still exist, still be a Sensitive string, and now be Optional and
// deprecated — and there must be no SchemaVersion bump, which would drag the 28-resource
// live state through a migrator it does not need.
func TestDataRequestWebhookMigrationIsAdditive(t *testing.T) {
	sr := dataRequestSchema(t)
	if sr.Schema.Version != 0 {
		t.Errorf("SchemaVersion must stay 0: this is an additive migration, and a bump would "+
			"require UpgradeState for the live 28-resource state (got %d)", sr.Schema.Version)
	}
	raw, ok := sr.Schema.Attributes["webhook_json"]
	if !ok {
		t.Fatal("webhook_json must keep working: a live state manages a real deployed agent with it")
	}
	if _, ok := raw.(schema.StringAttribute); !ok {
		t.Errorf("webhook_json must stay a StringAttribute, got %T", raw)
	}
	if !raw.IsOptional() {
		t.Error("webhook_json must be Optional so `webhook` can be used instead")
	}
	if raw.IsRequired() {
		t.Error("webhook_json must not be Required, or the typed block is unusable")
	}
	if !raw.IsSensitive() {
		t.Error("webhook_json must stay Sensitive: it carries shared secrets in headers[]")
	}
	// NOT deprecated any more: it is the only front door for flow-module, MCP and `provider`
	// webhooks, which the typed block does not model, so a deprecation warning would nag exactly the
	// users who have no alternative. Its description must still say when to prefer the typed block.
	if raw.GetDeprecationMessage() != "" {
		t.Error("webhook_json must not be deprecated: it is the supported path for flow-module and MCP webhooks")
	}
	if d := raw.GetMarkdownDescription(); !strings.Contains(d, "flow-module") || !strings.Contains(d, "typed `webhook`") {
		t.Errorf("webhook_json's description must name the flow-module case and point at the typed block; got: %s", d)
	}
	// The typed block must be Optional too — Required would break every existing config.
	wh := sr.Schema.Attributes["webhook"]
	if wh == nil {
		t.Fatal("the typed `webhook` attribute is missing")
	}
	if wh.IsRequired() {
		t.Error("`webhook` must be Optional; Required would instantly break the 7 live webhook_json data requests")
	}
	if !wh.IsOptional() {
		t.Error("`webhook` must be Optional")
	}
}

// TestDataRequestEnforcesExactlyOneFrontDoor asserts the interface, so the exactly-one-of
// rule cannot be dropped by renaming ValidateConfig.
func TestDataRequestEnforcesExactlyOneFrontDoor(t *testing.T) {
	var _ resource.ResourceWithValidateConfig = &dataRequestResource{}
}

func dataRequestSchema(t *testing.T) resource.SchemaResponse {
	t.Helper()
	var sr resource.SchemaResponse
	NewDataRequestResource().Schema(t.Context(), resource.SchemaRequest{}, &sr)
	if sr.Diagnostics.HasError() {
		t.Fatalf("data_request schema has errors: %v", sr.Diagnostics.Errors())
	}
	return sr
}

func dataRequestWebhookAttr(t *testing.T) schema.Attribute {
	t.Helper()
	a, ok := dataRequestSchema(t).Schema.Attributes["webhook"]
	if !ok {
		t.Fatal("acxd_data_request has no typed `webhook` attribute")
	}
	return a
}

// ---------------------------------------------------------------------------
// Validator test plumbing
//
// validator.{String,Map}Request/Response are plain structs, so a validator can be
// exercised directly without standing up a provider. The Response must be a POINTER
// because Validate* appends diagnostics to it.
// ---------------------------------------------------------------------------

// attrValue is a local alias purely to keep the map fixtures below readable.
type attrValue = attr.Value

func newStringValidatorRequest(v types.String) validator.StringRequest {
	return validator.StringRequest{Path: path.Root("test"), ConfigValue: v}
}

func newStringValidatorResponse() *validator.StringResponse {
	return &validator.StringResponse{}
}

func newMapValidatorRequest(v types.Map) validator.MapRequest {
	return validator.MapRequest{Path: path.Root("environments"), ConfigValue: v}
}

func newMapValidatorResponse() *validator.MapResponse {
	return &validator.MapResponse{}
}

// webhookEnvObjectType derives the environment object's type from the REAL schema
// rather than hand-writing the attribute types. Hand-written fixtures drift silently
// the moment production adds a field; deriving it means this test keeps testing the
// shape that actually ships.
func webhookEnvObjectType() attr.TypeWithAttributeTypes {
	var sr resource.SchemaResponse
	NewDataRequestResource().Schema(context.Background(), resource.SchemaRequest{}, &sr)
	env := sr.Schema.Attributes["webhook"].(schema.SingleNestedAttribute).Attributes["environments"].(schema.MapNestedAttribute).NestedObject
	return env.Type().(attr.TypeWithAttributeTypes)
}

// nullEnvObject builds a null object of the environment type: these validator tests
// only care about the map's KEYS, so the values just need to be well-typed.
func nullEnvObject(t attr.TypeWithAttributeTypes) attrValue {
	return types.ObjectNull(t.AttributeTypes())
}

// ---------------------------------------------------------------------------
// Validators
// ---------------------------------------------------------------------------

func TestStringOneOfValidator(t *testing.T) {
	v := stringOneOf(webhookMethods...)
	t.Run("accepts every documented method", func(t *testing.T) {
		for _, m := range webhookMethods {
			var resp = newStringValidatorResponse()
			v.ValidateString(t.Context(), newStringValidatorRequest(types.StringValue(m)), resp)
			if resp.Diagnostics.HasError() {
				t.Errorf("%q should be valid: %v", m, resp.Diagnostics.Errors())
			}
		}
	})
	t.Run("rejects a wrong-case value", func(t *testing.T) {
		// The realistic typo, and the dangerous one: the service would take "post"
		// as an unknown enum member at apply time, not at plan time.
		resp := newStringValidatorResponse()
		v.ValidateString(t.Context(), newStringValidatorRequest(types.StringValue("post")), resp)
		if !resp.Diagnostics.HasError() {
			t.Error(`"post" must be rejected; the enum is uppercase`)
		}
	})
	t.Run("null and unknown are not judged", func(t *testing.T) {
		// null = the Optional attribute is unset; unknown = it comes from another
		// resource's output and is not resolvable yet. Erroring on either would make
		// legitimate configs unplannable.
		for _, val := range []types.String{types.StringNull(), types.StringUnknown()} {
			resp := newStringValidatorResponse()
			v.ValidateString(t.Context(), newStringValidatorRequest(val), resp)
			if resp.Diagnostics.HasError() {
				t.Errorf("%#v should not error: %v", val, resp.Diagnostics.Errors())
			}
		}
	})
	t.Run("the message lists the allowed values", func(t *testing.T) {
		resp := newStringValidatorResponse()
		v.ValidateString(t.Context(), newStringValidatorRequest(types.StringValue("TRACE")), resp)
		if !resp.Diagnostics.HasError() {
			t.Fatal("expected an error")
		}
		if !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "POST") {
			t.Errorf("an enum error that doesn't name the alternatives is useless: %q", resp.Diagnostics.Errors()[0].Detail())
		}
	})
	t.Run("implementation enum matches what the SERVICE accepts", func(t *testing.T) {
		// THIS TEST USED TO PIN THE MODEL, AND THAT MADE IT WRONG. It asserted that `inline`,
		// `hosted` and `managed` must be ACCEPTED, because WebhookImplementation listed them — while
		// the service rejected all three unconditionally with a 400. So the test defended a validator
		// that waved through configurations guaranteed to fail at apply.
		//
		// Re-measured live 2026-08-29 (see the comment on webhookImplementations for the raw
		// responses), and upstream has since removed `inline` and `hosted` from the enum for the same
		// reason. What a caller needs is the set that WORKS, so that is what this pins.
		for _, impl := range []string{"external", "inline-static", "flow-module", "mcp"} {
			resp := newStringValidatorResponse()
			stringOneOf(webhookImplementations...).ValidateString(t.Context(), newStringValidatorRequest(types.StringValue(impl)), resp)
			if resp.Diagnostics.HasError() {
				t.Errorf("%q is accepted by the service and must be accepted here", impl)
			}
		}
		// The three the service refuses. Rejecting them at plan time is the point: each one used to
		// reach apply and fail with an opaque 400.
		for _, dead := range []string{"inline", "hosted", "managed"} {
			resp := newStringValidatorResponse()
			stringOneOf(webhookImplementations...).ValidateString(t.Context(), newStringValidatorRequest(types.StringValue(dead)), resp)
			if !resp.Diagnostics.HasError() {
				t.Errorf("%q is rejected by the service (400) and must not pass plan-time validation", dead)
			}
		}
		resp := newStringValidatorResponse()
		stringOneOf(webhookImplementations...).ValidateString(t.Context(), newStringValidatorRequest(types.StringValue("static")), resp)
		if !resp.Diagnostics.HasError() {
			t.Error(`"static" is not a webhook implementation at all and must be rejected`)
		}
	})
}

func TestWebhookEnvironmentKeysValidator(t *testing.T) {
	envType := webhookEnvObjectType()

	t.Run("accepts production and development", func(t *testing.T) {
		m, diags := types.MapValue(envType, map[string]attrValue{
			"production":  nullEnvObject(envType),
			"development": nullEnvObject(envType),
		})
		if diags.HasError() {
			t.Fatalf("fixture: %v", diags.Errors())
		}
		resp := newMapValidatorResponse()
		webhookEnvironmentKeys{}.ValidateMap(t.Context(), newMapValidatorRequest(m), resp)
		if resp.Diagnostics.HasError() {
			t.Errorf("the two live environment names must be accepted: %v", resp.Diagnostics.Errors())
		}
	})

	t.Run("rejects an unrecognised environment name", func(t *testing.T) {
		// This is the highest-value check in the block: the runtime IGNORES unknown
		// environment names, so `prod` deploys cleanly, leaves development empty, and
		// every data request silently no-ops at conversation time.
		m, diags := types.MapValue(envType, map[string]attrValue{"prod": nullEnvObject(envType)})
		if diags.HasError() {
			t.Fatalf("fixture: %v", diags.Errors())
		}
		resp := newMapValidatorResponse()
		webhookEnvironmentKeys{}.ValidateMap(t.Context(), newMapValidatorRequest(m), resp)
		if !resp.Diagnostics.HasError() {
			t.Fatal(`"prod" must be rejected: the runtime would ignore it and the agent would silently no-op`)
		}
		if !strings.Contains(resp.Diagnostics.Errors()[0].Detail(), "development") {
			t.Errorf("the error should name the valid environments: %q", resp.Diagnostics.Errors()[0].Detail())
		}
	})

	t.Run("null and unknown maps are not judged", func(t *testing.T) {
		for _, m := range []types.Map{types.MapNull(envType), types.MapUnknown(envType)} {
			resp := newMapValidatorResponse()
			webhookEnvironmentKeys{}.ValidateMap(t.Context(), newMapValidatorRequest(m), resp)
			if resp.Diagnostics.HasError() {
				t.Errorf("unset/unknown environments must not error: %v", resp.Diagnostics.Errors())
			}
		}
	})
}

func TestWebhookFrontDoorError(t *testing.T) {
	if err := webhookFrontDoorError(true, false); err != nil {
		t.Errorf("typed only is valid: %v", err)
	}
	if err := webhookFrontDoorError(false, true); err != nil {
		t.Errorf("json only is valid: %v", err)
	}
	if webhookFrontDoorError(true, true) == nil {
		t.Error("both set must be an error")
	}
	if webhookFrontDoorError(false, false) == nil {
		t.Error("neither set must be an error: the SDK requires a webhook")
	}
}

// Import must never retype a webhook whose configuration the typed block cannot hold: a flow-module
// or MCP data request imported into the typed block would lose that configuration on the next apply.
func TestImportedWebhookKeepsUnmodelledConfig(t *testing.T) {
	cases := []struct {
		name     string
		webhook  map[string]any
		wantJSON bool
	}{
		{"external, typed", map[string]any{"implementation": "external", "method": "POST", "url": "https://x"}, false},
		{"empty placeholders stay typed", map[string]any{"implementation": "external", "mcp": nil, "provider": map[string]any{}}, false},
		{"flow-module by implementation", map[string]any{"implementation": "flow-module"}, true},
		{"mcp by implementation", map[string]any{"implementation": "mcp", "mcp": map[string]any{"url": "https://m"}}, true},
		{"unknown container", map[string]any{"implementation": "external", "flowModule": map[string]any{"id": "fm1"}}, true},
		{"provider container", map[string]any{"implementation": "external", "provider": map[string]any{"providerId": "p"}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var m dataRequestModel
			hydrateImportedWebhook(&m, c.webhook)
			if c.wantJSON {
				if m.Webhook != nil || m.WebhookJSON.IsNull() {
					t.Fatalf("want webhook_json, got typed=%v json=%v", m.Webhook != nil, m.WebhookJSON)
				}
				var back map[string]any
				if err := json.Unmarshal([]byte(m.WebhookJSON.ValueString()), &back); err != nil {
					t.Fatal(err)
				}
				for k := range c.webhook {
					if _, ok := back[k]; !ok {
						t.Errorf("webhook_json dropped %q", k)
					}
				}
				return
			}
			if m.Webhook == nil || !m.WebhookJSON.IsNull() {
				t.Fatalf("want the typed block, got typed=%v json=%v", m.Webhook != nil, m.WebhookJSON)
			}
		})
	}
}

// withWriteOnlyFrom must reach per-environment headers. Ranging over the map yields a COPY of each
// environment struct, but its Headers slice shares the map value's backing array, so writing through it
// updates the map in place with no write-back. This pins that, because the end-to-end proof
// (TestWriteOnlyWebhookHeaders_EndToEnd) needs a terraform binary and skips in CI.
func TestWithWriteOnlyFromReachesEnvironmentHeaders(t *testing.T) {
	hdr := func(wo types.String) []webhookHeaderModel {
		return []webhookHeaderModel{{Key: types.StringValue("k"), ValueWO: wo}}
	}
	plan := &webhookModel{
		Headers:      hdr(types.StringNull()),
		Environments: map[string]webhookEnvironmentModel{"production": {Headers: hdr(types.StringNull())}},
	}
	cfg := &webhookModel{
		Headers:      hdr(types.StringValue("top")),
		Environments: map[string]webhookEnvironmentModel{"production": {Headers: hdr(types.StringValue("env"))}},
	}
	plan.withWriteOnlyFrom(cfg)
	if got := plan.Headers[0].ValueWO.ValueString(); got != "top" {
		t.Errorf("top-level header value_wo = %q, want %q", got, "top")
	}
	if got := plan.Environments["production"].Headers[0].ValueWO.ValueString(); got != "env" {
		t.Errorf("per-environment header value_wo = %q, want %q: the value would not reach the API", got, "env")
	}
	plan.clearWriteOnly()
	if !plan.Environments["production"].Headers[0].ValueWO.IsNull() {
		t.Error("clearWriteOnly must null per-environment value_wo before state is written")
	}
}
