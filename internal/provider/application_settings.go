// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Typed `acxd_application.settings`, the additive replacement for `settings_json`.
//
// WHY THIS IS A CORRECTNESS FIX, NOT ERGONOMICS: `defaultFlows` embeds
// flowId / knowledgeBaseId REFERENCES. Inside a JSON string Terraform cannot see
// them, so it cannot order create/destroy correctly and the user has to hand-write
// `depends_on` (the live example does exactly that). Typed, they become real graph
// edges: `flow_id = acxd_flow.escalate.flow_id`.
//
// MIGRATION SHAPE: `settings` and `settings_json` are both Optional, mutually exclusive
// (enforced in applicationResource.ValidateConfig), and both are funneled through the
// single builder settingsPayload → there is exactly ONE code path that produces the
// request's `settings` object. application_settings_test.go asserts the two front doors
// emit BYTE-IDENTICAL bodies, which is what makes the migration safe for the live application.

// ---------------------------------------------------------------------------
// The defaultFlows key-prefix landmine
// ---------------------------------------------------------------------------

// defaultFlow* are the JSON key prefixes for the DefaultFlows map.
//
// THE LANDMINE: the Smithy model declares these keys as @jsonName("NLX.Welcome") …, but live
// workspaces use "ACXD.Welcome" / "ACXD.Fallback" / "ACXD.Unknown" — verified against the deployed
// example-insurance application's own `settings`. Only the legacy beta gateway wanted "NLX.*". The service
// accepts unknown keys SILENTLY, so following the model here would produce an application whose
// default flows never bind: no error, just an application that never greets anybody.
const (
	defaultFlowPrefixACXD = "ACXD." // every live workspace observed
	defaultFlowPrefixNLX  = "NLX."  // legacy beta gateway, and the Smithy model's @jsonName
)

// resolveDefaultFlowKeyPrefix picks the prefix for one request.
//
// ACXD. UNLESS TOLD OTHERWISE, and the reasoning changed when `stage` was removed. This used to switch
// on the provider stage — `NLX.` for beta, `ACXD.` for everything else. There is no stage any more:
// the provider takes a region (or an explicit endpoint), and every GA and pre-GA workspace observed
// uses `ACXD.`. Only the legacy beta gateway wanted `NLX.`, and that is reachable solely through an
// explicit `endpoint`, where the person setting it is already choosing a non-default target and can
// set `key_prefix` alongside it.
//
// An explicit `default_flows.key_prefix` always wins, so a workspace whose keys match neither
// convention stays configurable without a provider release. A prefix given without its trailing dot
// is normalized rather than rejected, because "ACXD" vs "ACXD." is a typo, not an intent.
func resolveDefaultFlowKeyPrefix(explicit string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		if !strings.HasSuffix(p, ".") {
			p += "."
		}
		return p
	}
	return defaultFlowPrefixACXD
}

// ---------------------------------------------------------------------------
// Models (Smithy: ApplicationSettings and friends, applications.smithy)
// ---------------------------------------------------------------------------

type applicationSettingsModel struct {
	LanguageCode            types.String           `tfsdk:"language_code"`
	LanguageCodes           []types.String         `tfsdk:"language_codes"`
	LanguageSettings        []languageSettingModel `tfsdk:"language_settings"`
	Guardrails              []types.String         `tfsdk:"guardrails"`
	DefaultFlows            *defaultFlowsModel     `tfsdk:"default_flows"`
	Thresholds              *thresholdsModel       `tfsdk:"thresholds"`
	ConversationTTL         types.Int64            `tfsdk:"conversation_ttl"`
	AutoCorrection          types.Bool             `tfsdk:"auto_correction"`
	ChildDirected           types.Bool             `tfsdk:"child_directed"`
	RepeatOnIncomprehension types.Bool             `tfsdk:"repeat_on_incomprehension"`
	Clusters                *clusterSettingsModel  `tfsdk:"clusters"`
}

type languageSettingModel struct {
	LanguageCode      types.String `tfsdk:"language_code"`
	UseNativeLanguage types.Bool   `tfsdk:"use_native_language"`
	UseLex3pASR       types.Bool   `tfsdk:"use_lex3p_asr"`
	ProjectID         types.String `tfsdk:"project_id"`
	Region            types.String `tfsdk:"region"`
	Voice             types.String `tfsdk:"voice"`
}

type defaultFlowsModel struct {
	KeyPrefix   types.String        `tfsdk:"key_prefix"`
	Welcome     *defaultFlowModel   `tfsdk:"welcome"`
	Fallback    *defaultFlowModel   `tfsdk:"fallback"`
	Unknown     *defaultFlowKBModel `tfsdk:"unknown"`
	Escalation  *defaultFlowModel   `tfsdk:"escalation"`
	Frustration *defaultFlowModel   `tfsdk:"frustration"`
	Help        *defaultFlowModel   `tfsdk:"help"`
	Repeat      *defaultFlowModel   `tfsdk:"repeat"`
	Resume      *defaultFlowModel   `tfsdk:"resume"`
}

// defaultFlowModel is Smithy DefaultFlowConfig. defaultFlowKBModel is
// DefaultFlowConfigWithKnowledgeBase — a separate struct rather than one struct with an
// optional field, because the model only permits knowledgeBaseId on `unknown` and the
// framework rejects a struct carrying a field the schema does not declare.
type defaultFlowModel struct {
	FlowID       types.String   `tfsdk:"flow_id"`
	QuickReplies []types.String `tfsdk:"quick_replies"`
}

type defaultFlowKBModel struct {
	FlowID          types.String   `tfsdk:"flow_id"`
	KnowledgeBaseID types.String   `tfsdk:"knowledge_base_id"`
	QuickReplies    []types.String `tfsdk:"quick_replies"`
}

type thresholdsModel struct {
	IncomprehensionCount types.Int64 `tfsdk:"incomprehension_count"`
}

type clusterSettingsModel struct {
	Enabled         types.Bool             `tfsdk:"enabled"`
	Frequency       *clusterFrequencyModel `tfsdk:"frequency"`
	PhraseThreshold *clusterCountModel     `tfsdk:"phrase_threshold"`
	Retention       *clusterFrequencyModel `tfsdk:"retention"`
}

type clusterFrequencyModel struct {
	Count      types.Int64  `tfsdk:"count"`
	Resolution types.String `tfsdk:"resolution"`
}

type clusterCountModel struct {
	Count types.Int64 `tfsdk:"count"`
}

// ---------------------------------------------------------------------------
// Schema
// ---------------------------------------------------------------------------

// applicationSettingsSchema returns the typed `settings` attribute.
//
// Every leaf is Optional and nothing is Computed: the server materializes defaults for
// whatever is omitted, and a Computed leaf here would either churn (`null -> value` on
// the first read) or hide real drift. That mirrors the projection discipline
// refreshDeclaredJSON already applies to settings_json.
func applicationSettingsSchema() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional: true,
		MarkdownDescription: "Typed application settings. Preferred over `settings_json`, which it fully replaces — " +
			"set exactly one of the two. Typing this is what lets Terraform see the `flow_id` / " +
			"`knowledge_base_id` references in `default_flows` as real dependency edges " +
			"instead of opaque strings inside a JSON blob.",
		Attributes: map[string]schema.Attribute{
			// All three language fields below take the SAME LanguageCode enum as a deployment's
			// language_codes, so they share sdkLanguageCodes and its list validator. They were
			// unvalidated for a while, and a slip here is quieter than a deployment's: the I18N
			// build step iterates these, so a bogus code fails the BUILD with a generic error
			// that does not name the value.
			"language_code": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Primary language code, e.g. `en-US`.",
				Validators:          []validator.String{stringOneOf(sdkLanguageCodes...)},
			},
			"language_codes": schema.ListAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "All language codes the application supports.",
				Validators:          []validator.List{languageCodeMembers{}},
			},
			"language_settings": schema.ListNestedAttribute{
				Optional: true,
				MarkdownDescription: "Per-language configuration. The I18N build workflow requires an entry for " +
					"each language in `language_codes`.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"language_code": schema.StringAttribute{
							Required:            true,
							MarkdownDescription: "Language this entry configures.",
							Validators:          []validator.String{stringOneOf(sdkLanguageCodes...)},
						},
						"use_native_language": schema.BoolAttribute{
							Optional: true,
							// GONE FROM THE SERVICE, so this cannot do anything. Upstream deleted
							// `useNativeLanguage` from LanguageSetting on 2026-08-19, and the service agrees:
							// creating an application with
							// languageSettings:[{languageCode:"en-US",useNativeLanguage:true}] returns 201 and
							// the read echoes back {"languageCode":"en-US"} with the flag dropped (probed
							// 2026-08-29). Setting it is a silent no-op, not an error — which is exactly why it
							// needs saying here rather than being left to look supported.
							//
							// Deprecated rather than removed, on the same reasoning as
							// `language_settings[].region` and `acxd_workspace.version`: removing an attribute
							// breaks every configuration that names it, while a deprecation tells the reader
							// the truth and keeps their apply working.
							DeprecationMessage: "use_native_language has no effect: the service removed the field and silently " +
								"drops it. It will be removed in the next major version.",
							MarkdownDescription: "**Deprecated and inert.** Ran the conversation in this language natively " +
								"rather than translating to and from the application's primary `language_code`. The " +
								"service removed the field — it is accepted and silently dropped, so setting it does " +
								"nothing. Verified 2026-08-29: a create that sends it reads back without it.",
						},
						"use_lex3p_asr": schema.BoolAttribute{
							Optional: true,
							MarkdownDescription: "Use the Lex third-party speech-recognition engine for this language instead " +
								"of the default ASR. Voice modality only.",
						},
						"project_id": schema.StringAttribute{
							Optional: true,
							MarkdownDescription: "Identifier of the external localization project this language is translated in. " +
								"Empty string when unset, which is the model's own default.",
						},
						// DEAD UPSTREAM. `LanguageRegion` and this member were deleted from the SDK
						// model with the reason "service is always
						// Global; EU unsupported", and the live application record carries no
						// `region` at all — `languageSettings` returns only `languageCode` and
						// `useNativeLanguage`. So the `eu` this once advertised was never reachable.
						//
						// Kept in the schema rather than removed so existing state still decodes
						// without a schema-version bump and state upgrader; it is no longer sent.
						"region": schema.StringAttribute{
							Optional: true,
							DeprecationMessage: "region no longer exists in the ACXD API and is ignored. The service " +
								"is always Global and EU was never supported. Remove this attribute.",
							MarkdownDescription: "**Deprecated and ignored.** The ACXD API no longer has this field: " +
								"the service is always Global and `eu` was never supported. This " +
								"provider no longer sends it. Remove it from your configuration.",
						},
						"voice": schema.StringAttribute{
							Optional: true,
							MarkdownDescription: "Text-to-speech voice for this language, as the underlying speech service names " +
								"it. Voice modality only; ignored for chat.",
						},
					},
				},
			},
			"guardrails": schema.ListAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Guardrail ids to attach (e.g. `[acxd_guardrail.pii.id]`); sent as `guardrails[].guardrailId`.",
			},
			"default_flows": defaultFlowsSchema(),
			"thresholds": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Counters that decide when the application gives up on understanding a turn.",
				Attributes: map[string]schema.Attribute{
					"incomprehension_count": schema.Int64Attribute{
						Optional:            true,
						MarkdownDescription: "Consecutive incomprehensions before the fallback flow runs. Server default `2`.",
					},
				},
			},
			"conversation_ttl": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Conversation time-to-live in minutes. `1`–`60`; server default `5`.",
				// @range(min: 1, max: 60) in the model. Validated at plan time so an
				// out-of-range value is a config error instead of a mid-apply 400 that
				// leaves the run half-applied.
				Validators: []validator.Int64{int64Range(1, 60)},
			},
			"auto_correction":           schema.BoolAttribute{Optional: true, MarkdownDescription: "Server default `false`."},
			"child_directed":            schema.BoolAttribute{Optional: true, MarkdownDescription: "Server default `false`."},
			"repeat_on_incomprehension": schema.BoolAttribute{Optional: true, MarkdownDescription: "Server default `false`."},
			"clusters": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Utterance clustering (analytics).",
				Attributes: map[string]schema.Attribute{
					"enabled": schema.BoolAttribute{
						Optional:            true,
						MarkdownDescription: "Whether utterances are clustered at all. The three settings below are inert when false.",
					},
					"frequency": schema.SingleNestedAttribute{
						Optional:            true,
						MarkdownDescription: "How often clustering runs, as a count per resolution window.",
						Attributes: map[string]schema.Attribute{
							"count": schema.Int64Attribute{Optional: true, MarkdownDescription: "Server default `1`."},
							"resolution": schema.StringAttribute{
								Optional:            true,
								MarkdownDescription: "`HOUR` | `DAY` | `WEEK` | `MONTH`.",
							},
						},
					},
					"phrase_threshold": schema.SingleNestedAttribute{
						Optional: true,
						MarkdownDescription: "Minimum number of phrases that must accumulate before a cluster is reported, " +
							"which keeps one-off utterances out of the analytics.",
						Attributes: map[string]schema.Attribute{
							"count": schema.Int64Attribute{
								Optional:            true,
								MarkdownDescription: "Minimum `30`; server default `100`.",
								Validators:          []validator.Int64{int64AtLeast(30)},
							},
						},
					},
					"retention": schema.SingleNestedAttribute{
						Optional:            true,
						MarkdownDescription: "How long clustered utterances are kept before the service discards them.",
						Attributes: map[string]schema.Attribute{
							"count": schema.Int64Attribute{
								Optional:            true,
								MarkdownDescription: "Retention in days, `1`–`90`; server default `30`.",
								Validators:          []validator.Int64{int64Range(1, 90)},
							},
							"resolution": schema.StringAttribute{
								Optional:            true,
								MarkdownDescription: "`DAY` (the only value the model defines).",
							},
						},
					},
				},
			},
		},
	}
}

func defaultFlowsSchema() schema.SingleNestedAttribute {
	flow := func(desc string) schema.SingleNestedAttribute {
		return schema.SingleNestedAttribute{
			Optional:            true,
			MarkdownDescription: desc,
			Attributes: map[string]schema.Attribute{
				"flow_id": schema.StringAttribute{
					Optional:            true,
					MarkdownDescription: "Flow to run, e.g. `acxd_flow.escalate.flow_id`.",
				},
				"quick_replies": schema.ListAttribute{
					Optional:    true,
					ElementType: types.StringType,
					MarkdownDescription: "Tappable suggested replies shown with this trigger's message. Chat modality " +
						"only — voice has nothing to render them with.",
				},
			},
		}
	}
	return schema.SingleNestedAttribute{
		Optional: true,
		MarkdownDescription: "Flows bound to the application's built-in triggers. Written as `flow_id = acxd_flow.x.flow_id` " +
			"so Terraform creates the flows first — the whole reason this block is typed.",
		Attributes: map[string]schema.Attribute{
			// See the landmine comment at the top of this file.
			"key_prefix": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Escape hatch for the `defaultFlows` JSON key prefix, which " +
					"defaults to `ACXD.`. The service's API model documents `NLX.`, but live workspaces use " +
					"`ACXD.`. Set this only if your workspace disagrees with both — on import the prefix " +
					"is recovered from the data, so an imported application never needs it.",
			},
			"welcome":     flow("Runs at the start of a conversation."),
			"fallback":    flow("Runs when the incomprehension threshold is hit."),
			"unknown":     defaultFlowKBSchema(),
			"escalation":  flow("Runs on escalation to a human."),
			"frustration": flow("Runs when frustration is detected."),
			"help":        flow("Runs on a help request."),
			"repeat":      flow("Runs on a repeat request."),
			"resume":      flow("Runs when a conversation resumes."),
		},
	}
}

// defaultFlowKBSchema is `unknown`, the one slot the model lets carry a knowledge base
// (DefaultFlowConfigWithKnowledgeBase) — that reference is exactly the edge the live
// example currently expresses as a hand-written depends_on.
func defaultFlowKBSchema() schema.SingleNestedAttribute {
	return schema.SingleNestedAttribute{
		Optional:            true,
		MarkdownDescription: "Runs when the utterance matches nothing; may also consult a knowledge base.",
		Attributes: map[string]schema.Attribute{
			"flow_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Flow to run, e.g. `acxd_flow.knowledge_lookup.flow_id`.",
			},
			"knowledge_base_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Knowledge base to search, e.g. `acxd_knowledge_base.kb.id`.",
			},
			"quick_replies": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Tappable suggested replies shown with this trigger's message. Chat modality " +
					"only — voice has nothing to render them with.",
			},
		},
	}
}

// ---------------------------------------------------------------------------
// Validators (hand-rolled: the declarative ones live in
// terraform-plugin-framework-validators, which this provider deliberately does not
// depend on — same reasoning as applicationDataSource.ValidateConfig)
// ---------------------------------------------------------------------------

type int64RangeValidator struct {
	min, max int64
}

func int64Range(lo, hi int64) int64RangeValidator {
	return int64RangeValidator{min: lo, max: hi}
}

func int64AtLeast(lo int64) int64RangeValidator {
	return int64RangeValidator{min: lo, max: math.MaxInt64}
}

func (v int64RangeValidator) Description(_ context.Context) string {
	if v.max == math.MaxInt64 {
		return fmt.Sprintf("value must be at least %d", v.min)
	}
	return fmt.Sprintf("value must be between %d and %d inclusive", v.min, v.max)
}

func (v int64RangeValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v int64RangeValidator) ValidateInt64(ctx context.Context, req validator.Int64Request, resp *validator.Int64Response) {
	// Unknown means the value comes from another resource's output and is not resolvable
	// yet; judging it would fail legitimate configs.
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	got := req.ConfigValue.ValueInt64()
	if got < v.min || got > v.max {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid value",
			fmt.Sprintf("%s, got %d.", v.Description(ctx), got))
	}
}

// ---------------------------------------------------------------------------
// The one builder
// ---------------------------------------------------------------------------

// settingsPayload produces the request's `settings` object. It is the SINGLE code path
// behind both front doors, so the typed block and the deprecated JSON string cannot drift
// apart; application_settings_test.go pins them to byte-identical bodies.
//
// Exactly one of typed/raw is set (applicationResource.ValidateConfig enforces that);
// neither is an error because `settings` is @required on Create/Update.
func settingsPayload(typed *applicationSettingsModel, raw types.String) (any, error) {
	jsonSet := !raw.IsNull() && !raw.IsUnknown() && raw.ValueString() != ""
	// Re-check the front-door rule here as well as in ValidateConfig: plan time is where
	// the user sees it, but enforcing it on the write path too means no future caller can
	// bypass it (same belt-and-braces as buildWebhookBody).
	if err := settingsFrontDoorError(typed != nil, jsonSet); err != nil {
		return nil, err
	}
	if typed != nil {
		return buildApplicationSettings(typed), nil
	}
	var settings any
	if err := json.Unmarshal([]byte(raw.ValueString()), &settings); err != nil {
		return nil, fmt.Errorf("settings_json is not valid JSON: %w", err)
	}
	return settings, nil
}

// buildApplicationSettings maps the typed model to the SDK's ApplicationSettings JSON.
//
// Only attributes the user actually set are emitted. That is deliberate and load-bearing:
// sending a zero value for every unset leaf would overwrite the server's own defaults on
// the live application, and would also make the typed form produce a different body than
// the equivalent settings_json (breaking the migration's safety guarantee).
func buildApplicationSettings(m *applicationSettingsModel) map[string]any {
	out := map[string]any{}
	putString(out, "languageCode", m.LanguageCode)
	putStringList(out, "languageCodes", m.LanguageCodes)
	putInt(out, "conversationTTL", m.ConversationTTL)
	putBool(out, "autoCorrection", m.AutoCorrection)
	putBool(out, "childDirected", m.ChildDirected)
	putBool(out, "repeatOnIncomprehension", m.RepeatOnIncomprehension)

	if len(m.LanguageSettings) > 0 {
		list := make([]any, 0, len(m.LanguageSettings))
		for _, ls := range m.LanguageSettings {
			e := map[string]any{}
			putString(e, "languageCode", ls.LanguageCode)
			putBool(e, "useNativeLanguage", ls.UseNativeLanguage)
			putBool(e, "useLex3pAsr", ls.UseLex3pASR)
			putString(e, "projectId", ls.ProjectID)
			// `region` is deliberately NOT sent — see the attribute comment. The member was
			// deleted from the model, so sending it is at best ignored and at worst a future
			// 400 the moment the service validates unknown members strictly.
			putString(e, "voice", ls.Voice)
			list = append(list, e)
		}
		out["languageSettings"] = list
	}

	if len(m.Guardrails) > 0 {
		list := make([]any, 0, len(m.Guardrails))
		for _, g := range m.Guardrails {
			if g.IsNull() || g.IsUnknown() || g.ValueString() == "" {
				continue
			}
			// The wire shape is GuardrailReference{guardrailId}; the HCL is a flat list of
			// ids so users can write [acxd_guardrail.x.id] without a block per element.
			list = append(list, map[string]any{"guardrailId": g.ValueString()})
		}
		if len(list) > 0 {
			out["guardrails"] = list
		}
	}

	if df := buildDefaultFlows(m.DefaultFlows); len(df) > 0 {
		out["defaultFlows"] = df
	}

	if t := m.Thresholds; t != nil {
		th := map[string]any{}
		putInt(th, "incomprehensionCount", t.IncomprehensionCount)
		if len(th) > 0 {
			out["thresholds"] = th
		}
	}

	if c := m.Clusters; c != nil {
		cl := map[string]any{}
		putBool(cl, "enabled", c.Enabled)
		if f := c.Frequency; f != nil {
			e := map[string]any{}
			putInt(e, "count", f.Count)
			putString(e, "resolution", f.Resolution)
			if len(e) > 0 {
				cl["frequency"] = e
			}
		}
		if p := c.PhraseThreshold; p != nil {
			e := map[string]any{}
			putInt(e, "count", p.Count)
			if len(e) > 0 {
				cl["phraseThreshold"] = e
			}
		}
		if rt := c.Retention; rt != nil {
			e := map[string]any{}
			putInt(e, "count", rt.Count)
			putString(e, "resolution", rt.Resolution)
			if len(e) > 0 {
				cl["retention"] = e
			}
		}
		if len(cl) > 0 {
			out["clusters"] = cl
		}
	}
	return out
}

// buildDefaultFlows keys the map with the stage-correct prefix. See the landmine comment
// at the top of this file: getting this wrong yields an application that accepts the
// write and then never binds its default flows.
func buildDefaultFlows(m *defaultFlowsModel) map[string]any {
	if m == nil {
		return nil
	}
	prefix := resolveDefaultFlowKeyPrefix(m.KeyPrefix.ValueString())
	out := map[string]any{}
	// Suffixes come straight from the model's @jsonName values, minus the prefix.
	for _, s := range []struct {
		suffix string
		f      *defaultFlowModel
	}{
		{"Welcome", m.Welcome},
		{"Fallback", m.Fallback},
		{"Escalation", m.Escalation},
		{"Frustration", m.Frustration},
		{"Help", m.Help},
		{"Repeat", m.Repeat},
		{"Resume", m.Resume},
	} {
		if s.f == nil {
			continue
		}
		e := map[string]any{}
		putString(e, "flowId", s.f.FlowID)
		putStringList(e, "quickReplies", s.f.QuickReplies)
		if len(e) > 0 {
			out[prefix+s.suffix] = e
		}
	}
	if u := m.Unknown; u != nil {
		e := map[string]any{}
		putString(e, "flowId", u.FlowID)
		putString(e, "knowledgeBaseId", u.KnowledgeBaseID)
		putStringList(e, "quickReplies", u.QuickReplies)
		if len(e) > 0 {
			out[prefix+"Unknown"] = e
		}
	}
	return out
}

// putString/putBool/putInt/putStringList omit unset attributes.
//
// Null and unknown are both "the user did not give us this". An empty string is treated
// the same way, matching applicationModel.body's existing handling of `description`: our
// writes never send "", so the server reporting "" means unset, and round-tripping it
// would create a diff no apply can settle.
func putString(out map[string]any, key string, v types.String) {
	if v.IsNull() || v.IsUnknown() || v.ValueString() == "" {
		return
	}
	out[key] = v.ValueString()
}

// putBool sends `false` when the user wrote `false` — the live application's settings
// contain "repeatOnIncomprehension": false and "clusters.enabled": false, and dropping an
// explicit false would silently re-enable server defaults.
func putBool(out map[string]any, key string, v types.Bool) {
	if v.IsNull() || v.IsUnknown() {
		return
	}
	out[key] = v.ValueBool()
}

func putInt(out map[string]any, key string, v types.Int64) {
	if v.IsNull() || v.IsUnknown() {
		return
	}
	out[key] = v.ValueInt64()
}

func putStringList(out map[string]any, key string, vs []types.String) {
	if len(vs) == 0 {
		return
	}
	list := make([]any, 0, len(vs))
	for _, v := range vs {
		if v.IsNull() || v.IsUnknown() {
			continue
		}
		list = append(list, v.ValueString())
	}
	if len(list) > 0 {
		out[key] = list
	}
}

// ---------------------------------------------------------------------------
// The inverse: server settings -> the typed model. Used ONLY on import.
// ---------------------------------------------------------------------------

// settingsFromAPI is buildApplicationSettings' inverse.
//
// WHY IT EXISTS. Before it, importing an `acxd_application` filled the DEPRECATED `settings_json` and
// left the typed `settings` block empty. Two consequences, and the second is the serious one:
//
// 1. `terraform import` produced state written in the form the documentation tells you not to use.
// 2. A config using the typed block then swapped one for the other on its first plan — and that swap
// REPLACES THE BUILD AND THE DEPLOYMENT, because both key off the application's settings. So
// adopting a live application would have redeployed it. TestAccApplication_typedSettingsConverges has
// asserted `settings_json` stays absent for exactly this reason since before import was tested.
//
// Import is the main adoption path for an existing application, so it has to land in the recommended form.
// Found by adding an import step to that same test.
//
// ONLY SET WHAT THE SERVER SENT. Every field stays null unless present in the response, because a
// zero value is not the same as an absent one: `conversation_ttl = 0` would be a real (invalid) setting,
// whereas absent means "the service default applies". Populating zeros would produce a permanent diff
// against a config that omits them.
//
// NOT ROUND-TRIP EXACT BY DESIGN in one place: `language_settings[].region` is skipped, because the
// member was deleted from the model and this provider no longer sends it. Recovering it would put a
// value in state that no apply can ever reproduce.
func settingsFromAPI(b map[string]any) *applicationSettingsModel {
	if b == nil {
		return nil
	}
	m := &applicationSettingsModel{
		LanguageCode:            dsString(b, "languageCode"),
		ConversationTTL:         intFromAny(b["conversationTTL"]),
		AutoCorrection:          boolFromAny(b["autoCorrection"]),
		ChildDirected:           boolFromAny(b["childDirected"]),
		RepeatOnIncomprehension: boolFromAny(b["repeatOnIncomprehension"]),
		LanguageCodes:           stringsFromAny(b["languageCodes"]),
	}

	if raw, ok := b["languageSettings"].([]any); ok && len(raw) > 0 {
		for _, it := range raw {
			ls, ok := it.(map[string]any)
			if !ok {
				continue
			}
			m.LanguageSettings = append(m.LanguageSettings, languageSettingModel{
				LanguageCode:      dsString(ls, "languageCode"),
				UseNativeLanguage: boolFromAny(ls["useNativeLanguage"]),
				UseLex3pASR:       boolFromAny(ls["useLex3pAsr"]),
				ProjectID:         dsString(ls, "projectId"),
				// region: deliberately not recovered — deleted upstream, never sent.
				Region: types.StringNull(),
				Voice:  dsString(ls, "voice"),
			})
		}
	}

	// The wire shape is [{guardrailId}]; the HCL is a flat list of ids.
	if raw, ok := b["guardrails"].([]any); ok {
		for _, it := range raw {
			if g, ok := it.(map[string]any); ok {
				if id, _ := g["guardrailId"].(string); id != "" {
					m.Guardrails = append(m.Guardrails, types.StringValue(id))
				}
			}
		}
	}

	m.DefaultFlows = defaultFlowsFromAPI(b["defaultFlows"])

	if t, ok := b["thresholds"].(map[string]any); ok && len(t) > 0 {
		m.Thresholds = &thresholdsModel{IncomprehensionCount: intFromAny(t["incomprehensionCount"])}
	}

	if c, ok := b["clusters"].(map[string]any); ok && len(c) > 0 {
		cs := &clusterSettingsModel{Enabled: boolFromAny(c["enabled"])}
		if f, ok := c["frequency"].(map[string]any); ok {
			cs.Frequency = &clusterFrequencyModel{Count: intFromAny(f["count"]), Resolution: dsString(f, "resolution")}
		}
		if p, ok := c["phraseThreshold"].(map[string]any); ok {
			cs.PhraseThreshold = &clusterCountModel{Count: intFromAny(p["count"])}
		}
		if r, ok := c["retention"].(map[string]any); ok {
			cs.Retention = &clusterFrequencyModel{Count: intFromAny(r["count"]), Resolution: dsString(r, "resolution")}
		}
		m.Clusters = cs
	}
	return m
}

// defaultFlowsFromAPI reverses the prefixed-key map back into the typed block.
//
// THE PREFIX IS RECOVERED FROM THE DATA, not assumed. Keys arrive as `ACXD.Welcome` (or `NLX.Welcome`
// on the legacy beta gateway), and hardcoding either would drop every flow on the other. So the prefix
// is whatever precedes the first recognized suffix, and it is written back into `key_prefix` only when
// it is NOT the default — otherwise an imported application would carry an explicit `key_prefix` its
// config never set, which is a diff.
func defaultFlowsFromAPI(v any) *defaultFlowsModel {
	raw, ok := v.(map[string]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := &defaultFlowsModel{KeyPrefix: types.StringNull()}
	var seenPrefix string
	one := func(e map[string]any) *defaultFlowModel {
		return &defaultFlowModel{
			FlowID:       dsString(e, "flowId"),
			QuickReplies: stringsFromAny(e["quickReplies"]),
		}
	}
	for key, val := range raw {
		e, ok := val.(map[string]any)
		if !ok {
			continue
		}
		i := strings.LastIndex(key, ".")
		if i < 0 {
			continue
		}
		prefix, suffix := key[:i+1], key[i+1:]
		seenPrefix = prefix
		switch suffix {
		case "Welcome":
			out.Welcome = one(e)
		case "Fallback":
			out.Fallback = one(e)
		case "Escalation":
			out.Escalation = one(e)
		case "Frustration":
			out.Frustration = one(e)
		case "Help":
			out.Help = one(e)
		case "Repeat":
			out.Repeat = one(e)
		case "Resume":
			out.Resume = one(e)
		case "Unknown":
			out.Unknown = &defaultFlowKBModel{
				FlowID:          dsString(e, "flowId"),
				KnowledgeBaseID: dsString(e, "knowledgeBaseId"),
				QuickReplies:    stringsFromAny(e["quickReplies"]),
			}
		}
	}
	if seenPrefix != "" && seenPrefix != defaultFlowPrefixACXD {
		out.KeyPrefix = types.StringValue(seenPrefix)
	}
	return out
}

// intFromAny / boolFromAny return null rather than a zero value when the key is absent, because
// "unset" and "set to zero" are different states and conflating them creates a permanent diff.
func intFromAny(v any) types.Int64 {
	if f, ok := v.(float64); ok {
		return types.Int64Value(int64(f))
	}
	return types.Int64Null()
}

func boolFromAny(v any) types.Bool {
	if b, ok := v.(bool); ok {
		return types.BoolValue(b)
	}
	return types.BoolNull()
}
