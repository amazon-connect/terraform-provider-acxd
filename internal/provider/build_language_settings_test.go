// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"sort"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// `language_settings` on acxd_application_build and acxd_live_sync_script_build.
//
// Three things can regress independently, so each is tested at the layer where it would break:
// the request body (buildLanguageSettingsBody), the WIRING of that into each resource's real Create
// (a body builder that Create stopped calling would still pass a test of the builder alone), and the
// schema contract (ForceNew, the exact member set, the conflict with language_codes).

// --- helpers ------------------------------------------------------------------------------

type buildUnderTest struct {
	name     string
	resource func() resource.Resource
	// parent is the attribute that locates the build, and parentPath the collection it posts to.
	parent     string
	parentPath string
}

var buildsUnderTest = []buildUnderTest{
	{"acxd_application_build", NewBuildResource, "application_id", "/sdk/applications/parent-1/builds"},
	{"acxd_live_sync_script_build", NewLiveSyncScriptBuildResource, "live_sync_script_id", "/sdk/live-sync-scripts/parent-1/builds"},
}

func schemaOf(t *testing.T, r resource.Resource) schema.Schema {
	t.Helper()
	var sr resource.SchemaResponse
	r.Schema(t.Context(), resource.SchemaRequest{}, &sr)
	return sr.Schema
}

// objectOf builds a full object value for a schema: every attribute null except those in set. A config
// or plan has to carry every attribute, so tests name only the ones they care about.
func objectOf(t *testing.T, s schema.Schema, set map[string]tftypes.Value) tftypes.Value {
	t.Helper()
	ot := s.Type().TerraformType(t.Context()).(tftypes.Object)
	vals := make(map[string]tftypes.Value, len(ot.AttributeTypes))
	for name, typ := range ot.AttributeTypes {
		vals[name] = tftypes.NewValue(typ, nil)
	}
	for name, v := range set {
		if _, ok := ot.AttributeTypes[name]; !ok {
			t.Fatalf("schema has no attribute %q", name)
		}
		vals[name] = v
	}
	return tftypes.NewValue(ot, vals)
}

func tfString(v string) tftypes.Value { return tftypes.NewValue(tftypes.String, v) }

func codesValue(codes ...string) tftypes.Value {
	vals := make([]tftypes.Value, len(codes))
	for i, c := range codes {
		vals[i] = tfString(c)
	}
	return tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, vals)
}

// settingsValue builds language_settings; each entry names only the members it sets.
func settingsValue(t *testing.T, s schema.Schema, entries ...map[string]tftypes.Value) tftypes.Value {
	t.Helper()
	ot := s.Type().TerraformType(t.Context()).(tftypes.Object)
	lt := ot.AttributeTypes["language_settings"].(tftypes.List)
	et := lt.ElementType.(tftypes.Object)
	elems := make([]tftypes.Value, 0, len(entries))
	for _, e := range entries {
		vals := make(map[string]tftypes.Value, len(et.AttributeTypes))
		for name, typ := range et.AttributeTypes {
			vals[name] = tftypes.NewValue(typ, nil)
		}
		for name, v := range e {
			if _, ok := et.AttributeTypes[name]; !ok {
				t.Fatalf("language_settings has no member %q", name)
			}
			vals[name] = v
		}
		elems = append(elems, tftypes.NewValue(et, vals))
	}
	return tftypes.NewValue(lt, elems)
}

// capturedCreate runs the resource's real Create against a test server and returns the JSON body it
// POSTed to the builds collection, or nil if it never posted one.
func capturedCreate(t *testing.T, b buildUnderTest, set map[string]tftypes.Value) (posted map[string]any) {
	t.Helper()
	var mu sync.Mutex
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == b.parentPath {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			posted = map[string]any{}
			_ = json.Unmarshal(raw, &posted)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"buildId":"build-1","status":"PENDING"}`))
			return
		}
		// The terminal-state poll, and nothing else the test cares about.
		_, _ = w.Write([]byte(`{"buildId":"build-1","status":"BUILT"}`))
	}))

	r := b.resource()
	if cr, ok := r.(resource.ResourceWithConfigure); ok {
		cr.Configure(t.Context(), resource.ConfigureRequest{ProviderData: c}, &resource.ConfigureResponse{})
	}
	s := schemaOf(t, r)
	base := map[string]tftypes.Value{
		b.parent:       tfString("parent-1"),
		"content_hash": tfString("hash-1"),
		"workspace_id": tfString("test-workspace"),
	}
	if b.parent == "application_id" {
		base["skip_preflight"] = tftypes.NewValue(tftypes.Bool, true)
	}
	for k, v := range set {
		base[k] = v
	}
	req := resource.CreateRequest{Plan: tfsdk.Plan{Schema: s, Raw: objectOf(t, s, base)}}
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: s, Raw: objectOf(t, s, nil)}}
	r.Create(t.Context(), req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("Create failed: %v", resp.Diagnostics.Errors())
	}
	mu.Lock()
	defer mu.Unlock()
	return posted
}

// --- the request body ---------------------------------------------------------------------

func TestBuildLanguageSettingsBody(t *testing.T) {
	s := func(v string) types.String { return types.StringValue(v) }
	tests := []struct {
		name     string
		codes    []types.String
		settings []buildLanguageSettingModel
		want     []any
	}{
		{"neither is left out of the body", nil, nil, nil},
		{"empty slices are the same as unset", []types.String{}, []buildLanguageSettingModel{}, nil},
		{
			"codes alone send only the language code",
			[]types.String{s("en-US"), s("fr-FR")}, nil,
			[]any{map[string]any{"languageCode": "en-US"}, map[string]any{"languageCode": "fr-FR"}},
		},
		{
			"every member is carried, which is the point",
			nil,
			[]buildLanguageSettingModel{{
				LanguageCode: s("en-US"), UseLex3pASR: types.BoolValue(true), ProjectID: s("proj-9"), Voice: s("Joanna"),
			}},
			[]any{map[string]any{"languageCode": "en-US", "useLex3pAsr": true, "projectId": "proj-9", "voice": "Joanna"}},
		},
		{
			"an explicit false switch is sent, not mistaken for unset",
			nil,
			[]buildLanguageSettingModel{{LanguageCode: s("en-US"), UseLex3pASR: types.BoolValue(false)}},
			[]any{map[string]any{"languageCode": "en-US", "useLex3pAsr": false}},
		},
		{
			"unset members are not sent",
			nil,
			[]buildLanguageSettingModel{{LanguageCode: s("en-US")}},
			[]any{map[string]any{"languageCode": "en-US"}},
		},
		{
			"an empty project_id is never sent, even if validation were bypassed",
			nil,
			[]buildLanguageSettingModel{{LanguageCode: s("en-US"), ProjectID: s(""), Voice: s("")}},
			[]any{map[string]any{"languageCode": "en-US"}},
		},
		{
			"settings win if both arrive, as an unknown that resolves after validation can",
			[]types.String{s("fr-FR")},
			[]buildLanguageSettingModel{{LanguageCode: s("en-US")}},
			[]any{map[string]any{"languageCode": "en-US"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildLanguageSettingsBody(tc.codes, tc.settings); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

// --- wiring into Create -------------------------------------------------------------------

func TestBuildCreateSendsLanguageSettings(t *testing.T) {
	for _, b := range buildsUnderTest {
		t.Run(b.name, func(t *testing.T) {
			s := schemaOf(t, b.resource())

			t.Run("language_settings reaches the request with every member", func(t *testing.T) {
				posted := capturedCreate(t, b, map[string]tftypes.Value{
					"language_settings": settingsValue(t, s,
						map[string]tftypes.Value{
							"language_code": tfString("en-US"),
							"voice":         tfString("Joanna"),
							"project_id":    tfString("proj-9"),
							"use_lex3p_asr": tftypes.NewValue(tftypes.Bool, true),
						},
						map[string]tftypes.Value{"language_code": tfString("fr-FR")},
					),
				})
				want := []any{
					map[string]any{"languageCode": "en-US", "voice": "Joanna", "projectId": "proj-9", "useLex3pAsr": true},
					map[string]any{"languageCode": "fr-FR"},
				}
				if posted == nil || !reflect.DeepEqual(posted["languageSettings"], want) {
					t.Errorf("languageSettings = %#v, want %#v (whole body %#v)", posted["languageSettings"], want, posted)
				}
			})

			t.Run("language_codes still sends exactly what it always did", func(t *testing.T) {
				posted := capturedCreate(t, b, map[string]tftypes.Value{"language_codes": codesValue("en-US", "fr-FR")})
				want := []any{map[string]any{"languageCode": "en-US"}, map[string]any{"languageCode": "fr-FR"}}
				if posted == nil || !reflect.DeepEqual(posted["languageSettings"], want) {
					t.Errorf("languageSettings = %#v, want %#v", posted["languageSettings"], want)
				}
			})

			t.Run("neither sends no languageSettings at all", func(t *testing.T) {
				posted := capturedCreate(t, b, nil)
				if posted == nil {
					t.Fatal("Create never POSTed a build")
				}
				if v, ok := posted["languageSettings"]; ok {
					t.Errorf("languageSettings = %#v, want the key absent: omitting it is how an application build "+
						"asks for the application's configured languages", v)
				}
			})
		})
	}
}

// --- the schema contract ------------------------------------------------------------------

func TestBuildLanguageSettingsSchema(t *testing.T) {
	for _, b := range buildsUnderTest {
		t.Run(b.name, func(t *testing.T) {
			a, ok := schemaOf(t, b.resource()).Attributes["language_settings"].(schema.ListNestedAttribute)
			if !ok {
				t.Fatal("language_settings is missing or is not a list of objects")
			}
			if !a.Optional {
				t.Error("language_settings must be Optional: an unchanged configuration has to plan clean")
			}
			if a.Computed {
				t.Error("language_settings must not be Computed: Read never refreshes it, so a Computed value " +
					"would be unknown on every plan")
			}

			t.Run("exactly the SDK's members, none of the dead ones", func(t *testing.T) {
				// useNativeLanguage and region were removed from the SDK model, and the CloudFormation twin of this
				// shape dropped them on the service owner's instruction. Offering either here would advertise a
				// field the service ignores.
				var got []string
				for name := range a.NestedObject.Attributes {
					got = append(got, name)
				}
				sort.Strings(got)
				want := []string{"language_code", "project_id", "use_lex3p_asr", "voice"}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("members = %v, want %v", got, want)
				}
				if !a.NestedObject.Attributes["language_code"].IsRequired() {
					t.Error("language_code must be Required: an entry with no language configures nothing")
				}
			})

			t.Run("changing it replaces the build", func(t *testing.T) {
				// Builds are immutable. Without this a config edit plans an in-place update that silently does
				// nothing, which is the defect RequiresReplace was added to language_codes to prevent.
				lt := a.GetType().(types.ListType)
				ot := lt.ElemType.(types.ObjectType)
				vals := map[string]attr.Value{}
				for name, typ := range ot.AttrTypes {
					switch typ {
					case types.StringType:
						vals[name] = types.StringNull()
					case types.BoolType:
						vals[name] = types.BoolNull()
					}
				}
				vals["language_code"] = types.StringValue("en-US")
				populated := types.ListValueMust(lt.ElemType, []attr.Value{types.ObjectValueMust(ot.AttrTypes, vals)})

				nonNull := tftypes.NewValue(tftypes.String, "x")
				resp := &planmodifier.ListResponse{}
				for _, m := range a.PlanModifiers {
					m.PlanModifyList(t.Context(), planmodifier.ListRequest{
						State:      tfsdk.State{Raw: nonNull},
						Plan:       tfsdk.Plan{Raw: nonNull},
						StateValue: types.ListNull(lt.ElemType),
						PlanValue:  populated,
					}, resp)
				}
				if !resp.RequiresReplace {
					t.Error("changing language_settings must force replacement")
				}
			})

			t.Run("language_code is checked against the SDK enum at plan time", func(t *testing.T) {
				lc := a.NestedObject.Attributes["language_code"]
				if d := validateStringAttr(t, lc, types.StringValue("en-US")); d.HasError() {
					t.Errorf("en-US is a LanguageCode member: %v", d.Errors())
				}
				if d := validateStringAttr(t, lc, types.StringValue("klingon")); !d.HasError() {
					t.Error("a value outside the enum must be rejected at plan, not by the service mid-apply")
				}
			})

			t.Run("an empty project_id is refused", func(t *testing.T) {
				pid := a.NestedObject.Attributes["project_id"]
				if d := validateStringAttr(t, pid, types.StringValue("")); !d.HasError() {
					t.Error(`project_id = "" must be rejected: the service reads "" back as unset, so it could never match its own state`)
				}
				for _, ok := range []types.String{types.StringValue("proj-9"), types.StringNull(), types.StringUnknown()} {
					if d := validateStringAttr(t, pid, ok); d.HasError() {
						t.Errorf("%v must plan: %v", ok, d.Errors())
					}
				}
			})
		})
	}
}

func TestBuildLanguageSpellingsAreMutuallyExclusive(t *testing.T) {
	for _, b := range buildsUnderTest {
		t.Run(b.name, func(t *testing.T) {
			r := b.resource().(resource.ResourceWithValidateConfig)
			s := schemaOf(t, b.resource())
			one := settingsValue(t, s, map[string]tftypes.Value{"language_code": tfString("en-US")})
			ot := s.Type().TerraformType(t.Context()).(tftypes.Object)
			unknownSettings := tftypes.NewValue(ot.AttributeTypes["language_settings"], tftypes.UnknownValue)

			validate := func(set map[string]tftypes.Value) diag.Diagnostics {
				resp := &resource.ValidateConfigResponse{}
				r.ValidateConfig(t.Context(), resource.ValidateConfigRequest{
					Config: tfsdk.Config{Schema: s, Raw: objectOf(t, s, set)},
				}, resp)
				return resp.Diagnostics
			}

			if d := validate(map[string]tftypes.Value{"language_codes": codesValue("en-US"), "language_settings": one}); !d.HasError() {
				t.Error("both spellings set must be refused: two descriptions of one thing can disagree")
			}
			for name, set := range map[string]map[string]tftypes.Value{
				"neither":                    nil,
				"codes alone":                {"language_codes": codesValue("en-US")},
				"settings alone":             {"language_settings": one},
				"codes and unknown settings": {"language_codes": codesValue("en-US"), "language_settings": unknownSettings},
			} {
				// The unknown case is the one that matters: a value from another resource may resolve to
				// null, and refusing it would make a legitimate configuration unplannable.
				if d := validate(set); d.HasError() {
					t.Errorf("%s must be valid: %v", name, d.Errors())
				}
			}
		})
	}
}
