// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Plan-time validation for the two attributes whose typos cost a whole apply.
//
// `acxd_application_build` and the two `acxd_application_deployment` blocks are the tail of
// an apply: in examples/full the deployments are the last resources in the file and sit
// downstream of a build that polls for up to five minutes. An attribute that only fails
// when its request reaches the service therefore spends everything upstream first, which
// is the same bug class the CHANGELOG records for webhook environment names — a wrong
// value used to deploy cleanly and no-op silently, and now fails at plan.
//
// Every test below reads the validators OFF THE REAL SCHEMA rather than calling the
// helpers directly. Testing stringOneOf in isolation proves the helper works, which is
// already covered; what these need to prove is that the attribute is WIRED to it, so
// deleting the `Validators:` line fails a test instead of passing quietly.

func deploymentAttribute(t *testing.T, name string) schema.Attribute {
	t.Helper()
	var sr resource.SchemaResponse
	NewDeploymentResource().Schema(t.Context(), resource.SchemaRequest{}, &sr)
	a, ok := sr.Schema.Attributes[name]
	if !ok {
		t.Fatalf("acxd_application_deployment has no %q attribute", name)
	}
	return a
}

func buildAttribute(t *testing.T, name string) schema.Attribute {
	t.Helper()
	var sr resource.SchemaResponse
	NewBuildResource().Schema(t.Context(), resource.SchemaRequest{}, &sr)
	a, ok := sr.Schema.Attributes[name]
	if !ok {
		t.Fatalf("acxd_application_build has no %q attribute", name)
	}
	return a
}

// schemaStringValidators returns the validators an attribute actually ships with, failing
// the test when there are none: an empty slice is the exact regression these tests exist
// to catch, and a for-loop over nothing otherwise reports success.
func schemaStringValidators(t *testing.T, a schema.Attribute) []validator.String {
	t.Helper()
	sa, ok := a.(schema.StringAttribute)
	if !ok {
		t.Fatalf("expected a StringAttribute, got %T", a)
	}
	if len(sa.Validators) == 0 {
		t.Fatal("attribute ships no plan-time validators")
	}
	return sa.Validators
}

func schemaListValidators(t *testing.T, a schema.Attribute) []validator.List {
	t.Helper()
	la, ok := a.(schema.ListAttribute)
	if !ok {
		t.Fatalf("expected a ListAttribute, got %T", a)
	}
	if len(la.Validators) == 0 {
		t.Fatal("attribute ships no plan-time validators")
	}
	return la.Validators
}

func validateStringAttr(t *testing.T, a schema.Attribute, v types.String) diag.Diagnostics {
	t.Helper()
	var all diag.Diagnostics
	for _, val := range schemaStringValidators(t, a) {
		resp := newStringValidatorResponse()
		val.ValidateString(t.Context(), newStringValidatorRequest(v), resp)
		all.Append(resp.Diagnostics...)
	}
	return all
}

func validateLanguageCodes(t *testing.T, v types.List) diag.Diagnostics {
	t.Helper()
	var all diag.Diagnostics
	for _, val := range schemaListValidators(t, deploymentAttribute(t, "language_codes")) {
		resp := &validator.ListResponse{}
		val.ValidateList(t.Context(), validator.ListRequest{Path: path.Root("language_codes"), ConfigValue: v}, resp)
		all.Append(resp.Diagnostics...)
	}
	return all
}

func stringList(elems ...attr.Value) types.List {
	return types.ListValueMust(types.StringType, elems)
}

func TestDeploymentEnvironmentIsValidatedAtPlanTime(t *testing.T) {
	env := deploymentAttribute(t, "environment")

	t.Run("accepts every DeploymentEnvironment member", func(t *testing.T) {
		// applications.smithy:191-196. All four, not just the two the examples use: a
		// validator that only admits the tested pair would be worse than none.
		for _, v := range []string{"development", "qa", "staging", "production"} {
			if d := validateStringAttr(t, env, types.StringValue(v)); d.HasError() {
				t.Errorf("%q is a DeploymentEnvironment member and must plan: %v", v, d.Errors())
			}
		}
	})

	t.Run("rejects prod, the trained typo", func(t *testing.T) {
		// `prod` is what the provider's own `stage` argument calls production, and
		// examples/full names the block acxd_application_deployment "prod" while requiring
		// environment = "production". Getting this at plan is the whole point: the
		// deployments are the last thing that example applies.
		d := validateStringAttr(t, env, types.StringValue("prod"))
		if !d.HasError() {
			t.Fatal(`"prod" must be rejected; the enum member is "production"`)
		}
		if detail := d.Errors()[0].Detail(); !strings.Contains(detail, "production") {
			t.Errorf("the error has to name the value the user meant, got %q", detail)
		}
	})

	t.Run("rejects a wrong-case member", func(t *testing.T) {
		if d := validateStringAttr(t, env, types.StringValue("Production")); !d.HasError() {
			t.Error(`"Production" must be rejected; the enum is lowercase`)
		}
	})

	t.Run("null and unknown are not judged", func(t *testing.T) {
		// Neither case is reachable through a valid config — environment is Required, so the
		// framework rejects a null before a validator is consulted, and validators do not run
		// on import at all — but a validator that judged them would still be wrong: the guard
		// costs nothing and every other validator in the tree has it, so the invariant is worth
		// pinning rather than reasoning about per call site.
		for _, v := range []types.String{types.StringNull(), types.StringUnknown()} {
			if d := validateStringAttr(t, env, v); d.HasError() {
				t.Errorf("%#v must not error: %v", v, d.Errors())
			}
		}
	})
}

func TestBuildVersionLengthIsValidatedAtPlanTime(t *testing.T) {
	version := buildAttribute(t, "version")

	t.Run("accepts labels within BuildVersion's 16 characters", func(t *testing.T) {
		// @length(max: 16) BuildVersion (applications.smithy:188-189). "v1.3.0-rc1+build" is
		// exactly 16, so it pins the boundary as inclusive.
		for _, v := range []string{"v0.0.1", "v1.3.0", "v1.3.0-rc1+build"} {
			if d := validateStringAttr(t, version, types.StringValue(v)); d.HasError() {
				t.Errorf("%q is %d characters and must plan: %v", v, len(v), d.Errors())
			}
		}
	})

	t.Run("rejects a 17-character release label", func(t *testing.T) {
		over := "v1.3.0-rc1+build7"
		if len(over) != 17 {
			t.Fatalf("fixture must be one character over the limit, got %d", len(over))
		}
		d := validateStringAttr(t, version, types.StringValue(over))
		if !d.HasError() {
			t.Fatalf("%q is 17 characters and must be rejected", over)
		}
		detail := d.Errors()[0].Detail()
		if !strings.Contains(detail, "16") || !strings.Contains(detail, "17") {
			t.Errorf("the error has to give both the limit and the actual length, got %q", detail)
		}
	})

	t.Run("null and unknown are not judged", func(t *testing.T) {
		// version is Optional+Computed, so null is the common case (Create falls back to
		// v0.0.1). Unknown reaches a validator only when the config value itself is unresolved
		// — an interpolation from another resource — not merely because the attribute is
		// Computed: a validator sees req.ConfigValue, which is null, not unknown, when the
		// config simply omits it.
		for _, v := range []types.String{types.StringNull(), types.StringUnknown()} {
			if d := validateStringAttr(t, version, v); d.HasError() {
				t.Errorf("%#v must not error: %v", v, d.Errors())
			}
		}
	})
}

func TestDeploymentLanguageCodesAreValidatedAtPlanTime(t *testing.T) {
	t.Run("accepts LanguageCode members", func(t *testing.T) {
		// commons.smithy LanguageCode. es-419 is included deliberately: it is the one member whose
		// region is numeric, so any shape-based shortcut would reject it.
		got := validateLanguageCodes(t, stringList(
			types.StringValue("en-US"), types.StringValue("fr-CA"), types.StringValue("es-419")))
		if got.HasError() {
			t.Errorf("every element is a LanguageCode member and must plan: %v", got.Errors())
		}
	})

	t.Run("accepts the November 2026 additions", func(t *testing.T) {
		// 1.0.0 rejected these at plan time, so an application already using one could not be
		// managed. Every language field shares this list, so one check covers them all.
		for _, c := range []string{
			"af-ZA", "bn-IN", "cy-UK", "en-AB", "en-WL", "fa-IR", "ga-IE", "gl-ES",
			"he-IL", "hy-AM", "km-KH", "kn-IN", "lo-LA", "ml-IN", "mr-IN", "si-LK",
			"so-SO", "su-ID", "ta-IN", "te-IN", "tl-PH", "xh-UK", "zu-ZA",
		} {
			if got := validateLanguageCodes(t, stringList(types.StringValue(c))); got.HasError() {
				t.Errorf("%q is a LanguageCode member and must plan: %v", c, got.Errors())
			}
		}
	})

	t.Run("rejects the separator and case slips on en-US", func(t *testing.T) {
		// The realistic mistakes on the one code nearly every config writes. Left
		// unchecked, this attribute is written at the very end of an apply.
		for _, bad := range []string{"en_US", "en-us", "EN-US", "en"} {
			got := validateLanguageCodes(t, stringList(types.StringValue(bad)))
			if !got.HasError() {
				t.Errorf("%q is not a LanguageCode member and must be rejected", bad)
			}
		}
	})

	t.Run("the error names the offending element and a valid one", func(t *testing.T) {
		got := validateLanguageCodes(t, stringList(types.StringValue("en-US"), types.StringValue("de_DE")))
		if !got.HasError() {
			t.Fatal("expected an error for the second element")
		}
		err := got.Errors()[0]
		// Index in the path, because a list of a dozen codes gives the reader nothing to
		// go on otherwise.
		if p, ok := err.(diag.DiagnosticWithPath); !ok || !strings.Contains(p.Path().String(), "[1]") {
			t.Errorf("the diagnostic must point at language_codes[1], got %v", err)
		}
		if !strings.Contains(err.Detail(), "en-US") {
			t.Errorf("the error has to show what a valid code looks like, got %q", err.Detail())
		}
	})

	t.Run("null, unknown and unknown elements are not judged", func(t *testing.T) {
		// A null list means the attribute is unset and the request body defaults to
		// ["en-US"]; an unknown list or element comes from a value not yet resolved.
		cases := []types.List{
			types.ListNull(types.StringType),
			types.ListUnknown(types.StringType),
			stringList(types.StringUnknown()),
			stringList(types.StringNull()),
		}
		for _, v := range cases {
			if got := validateLanguageCodes(t, v); got.HasError() {
				t.Errorf("%#v must not error: %v", v, got.Errors())
			}
		}
	})
}

// The enum list is 110 strings copied by hand out of commons.smithy, which is exactly where
// a duplicated or empty entry hides unnoticed.
func TestDeploymentLanguageCodesListIsWellFormed(t *testing.T) {
	seen := make(map[string]bool, len(sdkLanguageCodes))
	for _, c := range sdkLanguageCodes {
		if c == "" {
			t.Error("empty language code in the list")
		}
		if seen[c] {
			t.Errorf("%q appears twice", c)
		}
		seen[c] = true
	}
	if len(seen) != 110 {
		t.Errorf("LanguageCode has 110 members in commons.smithy; the list holds %d unique entries", len(seen))
	}
}
