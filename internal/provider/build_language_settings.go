// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// language_settings for the two build resources (acxd_application_build and
// acxd_live_sync_script_build).
//
// Both builds send the SDK's `languageSettings`, a list of {languageCode, useLex3pAsr, projectId, voice}.
// They were reachable only through `language_codes`, a flat list of codes, which cannot carry the other
// three members: a per-language voice, a localisation project, or the Lex 3P ASR switch would have been
// silently dropped had the service started to act on them at build time. `language_settings` is the same
// shape as `acxd_application.settings.language_settings`, minus the two members the service removed.
//
// `language_codes` stays, un-deprecated, as the shorthand for the common case of codes and nothing else.
// The two are mutually exclusive: one body is built from whichever is set.
//
// Both are ForceNew (builds are immutable: the SDK has no update operation for them). Switching between
// the two therefore replaces the build even when the request body would be identical, which is worth
// knowing before moving an existing build from one to the other. It is not worth a plan modifier that
// compares the two spellings: nothing forces anyone to move.

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// buildLanguageSettingModel is one entry of `language_settings` on a build.
type buildLanguageSettingModel struct {
	LanguageCode types.String `tfsdk:"language_code"`
	UseLex3pASR  types.Bool   `tfsdk:"use_lex3p_asr"`
	ProjectID    types.String `tfsdk:"project_id"`
	Voice        types.String `tfsdk:"voice"`
}

// buildLanguageSettingsAttribute is the `language_settings` schema shared by both builds. `consequence`
// finishes the sentence about what leaving it out means, which differs: an application build falls back
// to the application's configured languages, a live sync script build cannot be deployed at all.
func buildLanguageSettingsAttribute(consequence string) schema.ListNestedAttribute {
	return schema.ListNestedAttribute{
		Optional: true,
		MarkdownDescription: "Languages to build, with per-language settings, sent as the SDK's `languageSettings`. " +
			"Use this instead of `language_codes` when you need a voice, a localisation project or the Lex 3P ASR " +
			"switch for a language; `language_codes` is the shorthand when you need only the codes. The two are " +
			"mutually exclusive. " + consequence + " Changing it replaces the build (builds are immutable), and so " +
			"does switching between `language_settings` and `language_codes`, even when the request would be identical.",
		PlanModifiers: []planmodifier.List{listplanmodifier.RequiresReplace()},
		NestedObject: schema.NestedAttributeObject{
			Attributes: map[string]schema.Attribute{
				"language_code": schema.StringAttribute{
					Required:            true,
					Validators:          []validator.String{stringOneOf(sdkLanguageCodes...)},
					MarkdownDescription: "Language this entry configures. A member of the SDK's LanguageCode enum, checked at plan time.",
				},
				"use_lex3p_asr": schema.BoolAttribute{
					Optional: true,
					MarkdownDescription: "Use the Lex third-party speech-recognition engine for this language instead of the " +
						"default ASR. Voice modality only.",
				},
				"project_id": schema.StringAttribute{
					Optional:   true,
					Validators: []validator.String{stringNotEmpty{}},
					MarkdownDescription: "Identifier of the external localisation project this language is translated in. " +
						"Omit it to leave the service default; an empty string is rejected at plan time, because the " +
						"service treats `\"\"` as unset and reads it back as unset, so a configuration that wrote one could " +
						"never match its own state.",
				},
				"voice": schema.StringAttribute{
					Optional: true,
					MarkdownDescription: "Text-to-speech voice for this language, as the underlying speech service names it. " +
						"Voice modality only; ignored for chat.",
				},
			},
		},
	}
}

// buildLanguageSettingsBody builds the `languageSettings` request member. It returns nil when neither
// spelling is set, which the caller leaves out of the body entirely: that is how an application build asks
// for the application's configured languages.
//
// `language_settings` wins if both somehow arrive (validateBuildLanguageSpelling refuses that at plan time,
// but an unknown value can resolve to set after validation has passed).
func buildLanguageSettingsBody(codes []types.String, settings []buildLanguageSettingModel) []any {
	if len(settings) > 0 {
		out := make([]any, 0, len(settings))
		for _, s := range settings {
			e := map[string]any{"languageCode": s.LanguageCode.ValueString()}
			putBool(e, "useLex3pAsr", s.UseLex3pASR)
			// An empty project_id is never sent: validation refuses it, and the read side treats the service's
			// default "" as unset, so sending one would be a value this provider cannot round-trip.
			if !s.ProjectID.IsNull() && !s.ProjectID.IsUnknown() && s.ProjectID.ValueString() != "" {
				e["projectId"] = s.ProjectID.ValueString()
			}
			if !s.Voice.IsNull() && !s.Voice.IsUnknown() && s.Voice.ValueString() != "" {
				e["voice"] = s.Voice.ValueString()
			}
			out = append(out, e)
		}
		return out
	}
	if len(codes) > 0 {
		out := make([]any, 0, len(codes))
		for _, c := range codes {
			out = append(out, map[string]any{"languageCode": c.ValueString()})
		}
		return out
	}
	return nil
}

// validateBuildLanguageSpelling enforces that `language_codes` and `language_settings` are not both set.
// Unknown counts as "not provably set": an unknown value (from another resource) may resolve to null, and
// refusing it would make a legitimate configuration unplannable. buildLanguageSettingsBody still has a
// defined answer if both do arrive.
func validateBuildLanguageSpelling(ctx context.Context, config tfsdk.Config, diags *diag.Diagnostics) {
	var codes, settings types.List
	diags.Append(config.GetAttribute(ctx, path.Root("language_codes"), &codes)...)
	diags.Append(config.GetAttribute(ctx, path.Root("language_settings"), &settings)...)
	if diags.HasError() {
		return
	}
	if isKnownSet(codes) && isKnownSet(settings) {
		diags.AddAttributeError(path.Root("language_settings"), "Conflicting language configuration",
			"`language_codes` and `language_settings` both describe the languages of this build; set one. "+
				"Use `language_settings` when a language needs a voice, project_id or use_lex3p_asr, "+
				"and `language_codes` when only the codes matter.")
	}
}

// isKnownSet reports a list that is known and non-null. An empty list counts as set: it is a deliberate
// value, and the body builder treats it the same as unset.
func isKnownSet(l types.List) bool {
	return !l.IsNull() && !l.IsUnknown()
}

// stringNotEmpty rejects "" at plan time. Null and unknown pass: they are "unset" and "not resolvable yet".
type stringNotEmpty struct{}

func (stringNotEmpty) Description(_ context.Context) string {
	return "value must not be an empty string"
}

func (v stringNotEmpty) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (stringNotEmpty) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	if req.ConfigValue.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(req.Path, "Empty value",
			fmt.Sprintf("%s must not be an empty string; omit it to leave the service default.", req.Path))
	}
}
