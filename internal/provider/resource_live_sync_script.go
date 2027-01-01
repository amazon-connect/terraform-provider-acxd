// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// liveSyncScriptResource manages an ACXD **Live Sync Script**.
//
// WHAT IT IS, because the name appears nowhere in the console: a live sync script is the SDK-facing
// name for the internal **Journey** resource — a sequence of steps driven by page events in a
// customer's browser (click, page load, entering the viewport), rather than a conversation turn. So
// this is a sibling of `acxd_application`, not a part of one: it has its own builds, its own
// deployments, and its own api key.
//
// WHY IT ARRIVED LATE. The domain was model-only when the rest of this provider was written — the
// Smithy shapes existed and every route answered `403`, the unmatched-route signature. The handlers
// were deployed some time before 2026-08-29, when a re-probe found the full lifecycle working. That is
// the whole reason this file exists, and the reason the mirror carries a dated staleness tripwire.
//
// EVERYTHING BELOW WAS MEASURED, NOT READ. The model and this service disagree often enough that
// modeling from the `.smithy` file alone produces a resource that does not work:
//
//   - `apiKey` is returned by Create AND Get, and is STABLE — the same value across three reads and a
//     PATCH. That is what makes it safe as a Computed attribute; a re-issued credential would rewrite
//     state on every refresh. It is a live credential, so it is Sensitive and listed in
//     TestSensitiveAttributeInventory.
//   - `steps` is FULLY TYPED, despite liveSyncScripts.smithy's own header comment describing it as
//     "an opaque `steps` document". Planning from that comment would have produced a JSON passthrough
//     and thrown away plan-time validation on a real contract. The comment is wrong; the shapes win.
//   - The LIST summary omits `steps` and `apiKey`, so a listing cannot reconstruct a script. Hence the
//     same split as applications: `data.acxd_live_sync_scripts` for discovery,
//     `data.acxd_live_sync_script` for one script's full shape.
//
// A step's genuinely open sub-shapes stay JSON, following the rule the rest of this provider uses —
// type a contract, pass through a document. `trigger.query` is a `Document`, and
// `state_modifications` nests `Operand` recursively, which Terraform's type system cannot express.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// Enums from liveSyncScripts.smithy, validated at plan time so a typo is not a mid-apply 400.
var (
	liveSyncStepActions   = []string{"continue", "end", "escalate"}
	liveSyncTriggerEvents = []string{"appear", "click", "enterViewport", "pageLoad"}
	liveSyncURLOperators  = []string{"contains", "matches_regex", "smart_match"}
)

type liveSyncURLConditionModel struct {
	Operator types.String `tfsdk:"operator"`
	Value    types.String `tfsdk:"value"`
}

type liveSyncTriggerModel struct {
	Event        types.String               `tfsdk:"event"`
	QueryJSON    types.String               `tfsdk:"query_json"`
	Once         types.Bool                 `tfsdk:"once"`
	Highlight    types.Bool                 `tfsdk:"highlight"`
	URLCondition *liveSyncURLConditionModel `tfsdk:"url_condition"`
}

type liveSyncVariationModel struct {
	Body       types.String   `tfsdk:"body"`
	Percentage types.Float64  `tfsdk:"percentage"`
	Tags       []types.String `tfsdk:"tags"`
}

type liveSyncStepModel struct {
	StepID                 types.String             `tfsdk:"step_id"`
	Name                   types.String             `tfsdk:"name"`
	Description            types.String             `tfsdk:"description"`
	Action                 types.String             `tfsdk:"action"`
	Group                  types.String             `tfsdk:"group"`
	Body                   types.String             `tfsdk:"body"`
	SkipTranslation        types.Bool               `tfsdk:"skip_translation"`
	Translated             types.Bool               `tfsdk:"translated"`
	Variations             []liveSyncVariationModel `tfsdk:"variations"`
	Trigger                *liveSyncTriggerModel    `tfsdk:"trigger"`
	StateModificationsJSON types.String             `tfsdk:"state_modifications_json"`
	Tags                   []types.String           `tfsdk:"tags"`
}

type liveSyncMetadataModel struct {
	Path types.String   `tfsdk:"path"`
	Tags []types.String `tfsdk:"tags"`
}

type liveSyncScriptModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`

	Name             types.String `tfsdk:"name"`
	Description      types.String `tfsdk:"description"`
	MainLanguageCode types.String `tfsdk:"main_language_code"`
	// types.List, NOT []types.String. An Optional+Computed list that a configuration omits arrives as
	// an UNKNOWN LIST at plan time, and a Go slice cannot represent that — the framework fails with
	// "Received unknown value, however the target type cannot handle unknown values". Only the
	// framework's own List type can.
	LanguageCodes types.List             `tfsdk:"language_codes"`
	Steps         []liveSyncStepModel    `tfsdk:"steps"`
	Metadata      *liveSyncMetadataModel `tfsdk:"metadata"`

	APIKey    types.String `tfsdk:"api_key"`
	CreatedAt types.String `tfsdk:"created_at"`
	UpdatedAt types.String `tfsdk:"updated_at"`
	UpdatedBy types.String `tfsdk:"updated_by"`
}

type liveSyncScriptResource struct{ c *client.Client }

// NewLiveSyncScriptResource returns the acxd_live_sync_script factory.
func NewLiveSyncScriptResource() resource.Resource { return &liveSyncScriptResource{} }

func (r *liveSyncScriptResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_live_sync_script"
}

func (r *liveSyncScriptResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A **Live Sync Script** — the SDK's name for what the console calls a " +
			"**Journey**: a sequence of steps triggered by events in a customer's browser (a click, a page " +
			"load, an element entering the viewport) rather than by a conversation turn.\n\n" +
			"It is a sibling of `acxd_application`, not part of one: it has its own builds " +
			"(`acxd_live_sync_script_build`), its own deployments (`acxd_live_sync_script_deployment`) and " +
			"its own `api_key`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server script id (UUID). Same value as the import id.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Script name, 1–100 characters of letters, digits, spaces, `_` or `-`. " +
					"Changed in place; it is not an identifier.",
				Validators: []validator.String{stringMaxLen(100)},
			},
			"description": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Human description, up to 200 printable ASCII characters. Non-ASCII is " +
					"rejected by the service.",
				Validators: []validator.String{stringMaxLen(200)},
			},
			// OPTIONAL **AND COMPUTED**, both of them, because the service supplies a default. That
			// combination is the fix for a specific pair of bugs this resource hit in one test run:
			//
			//	Optional alone -> the service returns "en-US" for a config that never mentioned a
			//	                 language. Refreshing it writes "en-US" into state and every later plan
			//	                 proposes `main_language_code = "en-US" -> null`. Forever.
			//	Guarded refresh -> stops the phantom diff, but then IMPORT cannot hydrate it either:
			//	                 Read cannot distinguish "the user omitted it" from "there is no config
			//	                 yet", since both are null in state.
			//
			// Optional+Computed resolves both: a server-supplied value is legitimate state rather than a
			// diff, and import gets a faithful snapshot. The accepted trade is that REMOVING the
			// attribute from a configuration no longer reverts it — Terraform cannot tell "unset" from
			// "keep what is there" — which is the standard bargain for a server-defaulted field.
			"main_language_code": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Primary language, e.g. `en-US`. Defaults to `en-US` server-side, so this reads back populated even when omitted.",
				Validators:          []validator.String{stringOneOf(sdkLanguageCodes...)},
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"language_codes": schema.ListAttribute{
				Optional:            true,
				Computed:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Languages this script serves, e.g. `[\"en-US\"]`. Server-defaulted, so it reads back populated even when omitted.",
				PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()},
			},
			"metadata": schema.SingleNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Organizational metadata: a folder-style `path` and up to five free-form tags.",
				Attributes: map[string]schema.Attribute{
					"path": schema.StringAttribute{
						Optional:            true,
						MarkdownDescription: "Folder-style path, up to 512 characters.",
						Validators:          []validator.String{stringMaxLen(512)},
					},
					"tags": schema.ListAttribute{
						Optional:            true,
						ElementType:         types.StringType,
						MarkdownDescription: "Up to five tags, each 1–256 characters. These are organizational labels, not analytics tags.",
					},
				},
			},
			"steps": schema.ListNestedAttribute{
				Required: true,
				MarkdownDescription: "The script body, in order. **Typed rather than a JSON blob**: the model " +
					"describes `steps` as an opaque document in a comment, but defines it fully, so a typo in " +
					"a step is caught at plan time.",
				NestedObject: schema.NestedAttributeObject{Attributes: liveSyncStepAttributes()},
			},
			"api_key": schema.StringAttribute{
				Computed: true,
				// A LIVE CREDENTIAL, returned by Create and Get. Sensitive keeps it out of CLI output;
				// state itself holds it in cleartext, so an encrypted backend is not optional here.
				// Safe as Computed because it is STABLE — verified identical across three reads and a
				// PATCH. A re-issued key would rewrite state on every refresh.
				Sensitive: true,
				MarkdownDescription: "Key the browser SDK uses to reach this script. **Sensitive** and " +
					"cleartext in state — use an encrypted remote backend. Server-issued and stable; it does " +
					"not change when the script is updated.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Server creation timestamp.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Server last-modified timestamp."},
			"updated_by": schema.StringAttribute{Computed: true, MarkdownDescription: "Who last changed it, as reported by the service."},
		},
	}
}

// liveSyncStepAttributes is split out because a step is the substance of a script and the block is
// long; keeping it here rather than inline makes the resource schema readable.
func liveSyncStepAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"step_id": schema.StringAttribute{
			Required: true,
			MarkdownDescription: "Step id, which must be a **UUID** — the service rejects anything else. " +
				"Caller-supplied, so pin it: like `acxd_slot_type.values[].value_id`, letting it change " +
				"re-keys the step and anything referring to it.",
		},
		"body": schema.StringAttribute{
			Required:            true,
			MarkdownDescription: "The step's text, up to 1000 characters.",
			Validators:          []validator.String{stringMaxLen(1000)},
		},
		"name": schema.StringAttribute{
			Optional:            true,
			MarkdownDescription: "Step name, up to 100 characters.",
			Validators:          []validator.String{stringMaxLen(100)},
		},
		"description": schema.StringAttribute{
			Optional:            true,
			MarkdownDescription: "Step description, up to 200 characters.",
			Validators:          []validator.String{stringMaxLen(200)},
		},
		"action": schema.StringAttribute{
			Optional:            true,
			MarkdownDescription: "What happens after this step: `continue`, `end` or `escalate`.",
			Validators:          []validator.String{stringOneOf(liveSyncStepActions...)},
		},
		"group": schema.StringAttribute{
			Optional:            true,
			MarkdownDescription: "Group label used to bundle steps, up to 100 characters.",
			Validators:          []validator.String{stringMaxLen(100)},
		},
		"skip_translation": schema.BoolAttribute{
			Optional:            true,
			MarkdownDescription: "Leave the body untranslated for non-primary languages.",
		},
		"translated": schema.BoolAttribute{
			Optional:            true,
			MarkdownDescription: "Whether the body has been translated. Normally server-maintained; set it only if you are managing translations yourself.",
		},
		"tags": schema.ListAttribute{
			Optional:            true,
			ElementType:         types.StringType,
			MarkdownDescription: "Analytics tag names attached to this step. Unlike `metadata.tags`, these reference `acxd_analytics_tag`.",
		},
		"variations": schema.ListNestedAttribute{
			Optional:            true,
			MarkdownDescription: "Alternative bodies for A/B testing, each with a percentage of traffic.",
			NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
				"body": schema.StringAttribute{
					Optional:            true,
					MarkdownDescription: "Variant text, up to 1000 characters.",
					Validators:          []validator.String{stringMaxLen(1000)},
				},
				"percentage": schema.Float64Attribute{
					Optional:            true,
					MarkdownDescription: "Share of traffic, 0–100. The service does not check that a step's variants sum to 100.",
				},
				"tags": schema.ListAttribute{
					Optional:            true,
					ElementType:         types.StringType,
					MarkdownDescription: "Analytics tag names for this variant.",
				},
			}},
		},
		"trigger": schema.SingleNestedAttribute{
			Optional:            true,
			MarkdownDescription: "What causes the step to fire. Omit it for a step reached by the preceding step's `action`.",
			Attributes: map[string]schema.Attribute{
				"event": schema.StringAttribute{
					Optional:            true,
					MarkdownDescription: "`click`, `pageLoad`, `appear` or `enterViewport`.",
					Validators:          []validator.String{stringOneOf(liveSyncTriggerEvents...)},
				},
				"query_json": schema.StringAttribute{
					Optional: true,
					// A `Document` in the model — genuinely open — so it stays JSON rather than being
					// hand-modeled, matching acxd_guardrail.behavior_json.
					MarkdownDescription: "Element selector as JSON. Open-ended in the model, so it is passed through unchanged.",
					PlanModifiers:       []planmodifier.String{jsonSemanticEquality{}},
				},
				"once": schema.BoolAttribute{
					Optional:            true,
					MarkdownDescription: "Fire at most once per session.",
				},
				"highlight": schema.BoolAttribute{
					Optional:            true,
					MarkdownDescription: "Visually highlight the matched element.",
				},
				"url_condition": schema.SingleNestedAttribute{
					Optional:            true,
					MarkdownDescription: "Restrict the trigger to matching page URLs.",
					Attributes: map[string]schema.Attribute{
						"operator": schema.StringAttribute{
							Optional:            true,
							MarkdownDescription: "`contains`, `matches_regex` or `smart_match`.",
							Validators:          []validator.String{stringOneOf(liveSyncURLOperators...)},
						},
						"value": schema.StringAttribute{
							Optional:            true,
							MarkdownDescription: "The URL fragment or pattern to match.",
						},
					},
				},
			},
		},
		"state_modifications_json": schema.StringAttribute{
			Optional: true,
			// SimpleStateModification nests Operand, which nests further — Terraform's type system
			// cannot express it, the same reason acxd_modality.properties_json stays JSON.
			MarkdownDescription: "Context-variable writes performed by this step, as a JSON array. Kept as " +
				"JSON because the shape nests operands recursively.",
			PlanModifiers: []planmodifier.String{jsonSemanticEquality{}},
		},
	}
}

func (r *liveSyncScriptResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// body builds the create/update payload. Update sends the SAME full body as create: a partial PATCH is
// how the sibling domains produce a 500 (slot types demand `values`, articles and live-sync
// deployments answer 500 for a partial body), so this never sends less than everything it manages.
func (m *liveSyncScriptModel) body() (map[string]any, error) {
	steps := make([]any, 0, len(m.Steps))
	for i, s := range m.Steps {
		step := map[string]any{"stepId": s.StepID.ValueString(), "body": s.Body.ValueString()}
		putIfSet(step, "name", s.Name)
		putIfSet(step, "description", s.Description)
		putIfSet(step, "action", s.Action)
		putIfSet(step, "group", s.Group)
		putBoolIfSet(step, "skipTranslation", s.SkipTranslation)
		putBoolIfSet(step, "translated", s.Translated)
		// Step and variation tags are AnalyticsTagReference objects, `{ label }`, not strings. Sent as
		// strings they were refused with 400 "steps[0].tags[0] must be an object." (measured live
		// 2026-12-22). The script's own metadata.tags below are plain strings.
		if tags := tfStrings(s.Tags); len(tags) > 0 {
			step["tags"] = tagLabelObjects(tags)
		}
		if len(s.Variations) > 0 {
			vars := make([]any, 0, len(s.Variations))
			for _, v := range s.Variations {
				vm := map[string]any{}
				putIfSet(vm, "body", v.Body)
				if !v.Percentage.IsNull() && !v.Percentage.IsUnknown() {
					vm["percentage"] = v.Percentage.ValueFloat64()
				}
				if t := tfStrings(v.Tags); len(t) > 0 {
					vm["tags"] = tagLabelObjects(t)
				}
				vars = append(vars, vm)
			}
			step["variations"] = vars
		}
		if s.Trigger != nil {
			tr := map[string]any{}
			putIfSet(tr, "event", s.Trigger.Event)
			putBoolIfSet(tr, "once", s.Trigger.Once)
			putBoolIfSet(tr, "highlight", s.Trigger.Highlight)
			if !s.Trigger.QueryJSON.IsNull() && s.Trigger.QueryJSON.ValueString() != "" {
				var q any
				if err := json.Unmarshal([]byte(s.Trigger.QueryJSON.ValueString()), &q); err != nil {
					return nil, fmt.Errorf("steps[%d].trigger.query_json is not valid JSON: %w", i, err)
				}
				tr["query"] = q
			}
			if uc := s.Trigger.URLCondition; uc != nil {
				c := map[string]any{}
				putIfSet(c, "operator", uc.Operator)
				putIfSet(c, "value", uc.Value)
				if len(c) > 0 {
					tr["urlCondition"] = c
				}
			}
			if len(tr) > 0 {
				step["trigger"] = tr
			}
		}
		if !s.StateModificationsJSON.IsNull() && s.StateModificationsJSON.ValueString() != "" {
			var sm any
			if err := json.Unmarshal([]byte(s.StateModificationsJSON.ValueString()), &sm); err != nil {
				return nil, fmt.Errorf("steps[%d].state_modifications_json is not valid JSON: %w", i, err)
			}
			step["stateModifications"] = sm
		}
		steps = append(steps, step)
	}

	out := map[string]any{"name": m.Name.ValueString(), "steps": steps}
	putIfSet(out, "description", m.Description)
	putIfSet(out, "mainLanguageCode", m.MainLanguageCode)
	if lc := listStrings(m.LanguageCodes); len(lc) > 0 {
		out["languageCodes"] = lc
	}
	if m.Metadata != nil {
		md := map[string]any{}
		putIfSet(md, "path", m.Metadata.Path)
		if t := tfStrings(m.Metadata.Tags); len(t) > 0 {
			md["tags"] = t
		}
		if len(md) > 0 {
			out["metadata"] = md
		}
	}
	return out, nil
}

// applyServer copies the server-owned attributes onto the model.
//
// `steps`, `name` and the rest of the configured fields are LEFT ALONE in the steady state, so the
// configuration stays authoritative and the service's own normalisation cannot manufacture a diff —
// the same discipline as acxd_flow. What is refreshed is what the caller does not write.
func (m *liveSyncScriptModel) applyServer(b map[string]any) {
	if v := firstString(b, "liveSyncScriptId"); v != "" {
		m.ID = types.StringValue(v)
	}
	m.APIKey = refreshOptionalString(m.APIKey, b["apiKey"])
	// The server-defaulted language attributes are hydrated HERE rather than in refreshConfigured, so
	// Create and Update resolve them too. They are Optional+Computed, and the framework rejects a
	// Computed attribute still unknown after apply — which is precisely how a config that omitted
	// `language_codes` failed with a value-conversion error.
	m.MainLanguageCode = refreshOptionalString(m.MainLanguageCode, b["mainLanguageCode"])
	m.LanguageCodes = resolveServerList(m.LanguageCodes, b["languageCodes"])
	if ts := sdkTimestampToString(b["createdAt"]); !ts.IsNull() {
		m.CreatedAt = ts
	}
	if ts := sdkTimestampToString(b["updatedAt"]); !ts.IsNull() {
		m.UpdatedAt = ts
	}
	m.UpdatedBy = sdkString(b["updatedBy"])
}

// refreshConfigured re-reads the attributes a caller owns, so an edit made outside Terraform becomes a
// visible diff. Scalars only: `steps` is deliberately not refreshed, because projecting a step list
// back onto the configuration is the kind of round-trip that manufactures permanent diffs, and
// `nodes_json` on acxd_flow made the same call. Drift inside `steps` is therefore not detected — said
// plainly in the schema docs rather than left for someone to discover.
func (m *liveSyncScriptModel) refreshConfigured(b map[string]any) {
	// `name` is Required, so a configuration always supplies one and a differing server value is drift
	// by definition. Unconditional is right here.
	m.Name = refreshOptionalString(m.Name, b["name"])
	m.Description = refreshOptionalString(m.Description, b["description"])

	// The language attributes are handled by applyServer, which every path calls — see the note there.
}

func (r *liveSyncScriptResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m liveSyncScriptModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid acxd_live_sync_script configuration", err.Error())
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "POST", "/sdk/live-sync-scripts", body)
	if err != nil {
		resp.Diagnostics.AddError("Create live_sync_script failed", err.Error())
		return
	}
	m.applyServer(res.Body)
	// Every Computed attribute must be resolved before the state write or the framework rejects the
	// apply. Create returns all of them, so a null here would be a service change worth surfacing.
	if m.APIKey.IsUnknown() {
		m.APIKey = types.StringNull()
	}
	if m.UpdatedAt.IsUnknown() {
		m.UpdatedAt = types.StringNull()
	}
	if m.MainLanguageCode.IsUnknown() {
		m.MainLanguageCode = types.StringNull()
	}
	if m.LanguageCodes.IsUnknown() {
		m.LanguageCodes = stringListValue(nil)
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *liveSyncScriptResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m liveSyncScriptModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/live-sync-scripts/"+m.ID.ValueString(), nil)
	if err != nil {
		// This domain returns a PROPER 404 for a missing script, which several older ones do not — so
		// the tri-state gymnastics elsewhere in this provider are not needed here.
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "live_sync_script "+m.ID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddError("Read live_sync_script failed", err.Error())
		return
	}
	m.applyServer(res.Body)
	m.refreshConfigured(res.Body)
	// EXCEPTION — import: with no prior configuration there are no steps in state, and a script
	// without them is useless as a snapshot. Take the server's list verbatim in that case only.
	if len(m.Steps) == 0 {
		m.Steps = stepsFromServer(res.Body["steps"])
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// stepsFromServer rebuilds the typed step list from a response, for import only.
func stepsFromServer(v any) []liveSyncStepModel {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]liveSyncStepModel, 0, len(raw))
	for _, item := range raw {
		s, ok := item.(map[string]any)
		if !ok {
			continue
		}
		step := liveSyncStepModel{
			StepID:      sdkString(s["stepId"]),
			Body:        sdkString(s["body"]),
			Name:        sdkString(s["name"]),
			Description: sdkString(s["description"]),
			Action:      sdkString(s["action"]),
			Group:       sdkString(s["group"]),
		}
		if b, ok := s["skipTranslation"].(bool); ok {
			step.SkipTranslation = types.BoolValue(b)
		}
		if b, ok := s["translated"].(bool); ok {
			step.Translated = types.BoolValue(b)
		}
		step.Tags = tagLabelsFromAny(s["tags"])
		if sm, ok := s["stateModifications"]; ok && sm != nil {
			step.StateModificationsJSON = sdkJSONString(sm)
		}
		if tr, ok := s["trigger"].(map[string]any); ok {
			t := &liveSyncTriggerModel{Event: sdkString(tr["event"])}
			if b, ok := tr["once"].(bool); ok {
				t.Once = types.BoolValue(b)
			}
			if b, ok := tr["highlight"].(bool); ok {
				t.Highlight = types.BoolValue(b)
			}
			if q, ok := tr["query"]; ok && q != nil {
				t.QueryJSON = sdkJSONString(q)
			}
			if uc, ok := tr["urlCondition"].(map[string]any); ok {
				t.URLCondition = &liveSyncURLConditionModel{
					Operator: sdkString(uc["operator"]),
					Value:    sdkString(uc["value"]),
				}
			}
			step.Trigger = t
		}
		if vs, ok := s["variations"].([]any); ok {
			for _, vi := range vs {
				vm, ok := vi.(map[string]any)
				if !ok {
					continue
				}
				v := liveSyncVariationModel{Body: sdkString(vm["body"]), Tags: tagLabelsFromAny(vm["tags"])}
				if p, ok := vm["percentage"].(float64); ok {
					v.Percentage = types.Float64Value(p)
				}
				step.Variations = append(step.Variations, v)
			}
		}
		out = append(out, step)
	}
	return out
}

func (r *liveSyncScriptResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m liveSyncScriptModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var prior liveSyncScriptModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid acxd_live_sync_script configuration", err.Error())
		return
	}
	// A PATCH without `metadata` keeps it, and null or {} is ignored; only both fields sent empty clear it.
	if prior.Metadata != nil {
		md := map[string]any{"path": "", "tags": []any{}}
		if now, ok := body["metadata"].(map[string]any); ok {
			maps.Copy(md, now)
		}
		body["metadata"] = md
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "PATCH", "/sdk/live-sync-scripts/"+prior.ID.ValueString(), body)
	if err != nil {
		resp.Diagnostics.AddError("Update live_sync_script failed", err.Error())
		return
	}
	m.ID = prior.ID
	// Carry the prior credential forward: it is stable, and the plan holds it as unknown.
	m.APIKey = prior.APIKey
	m.CreatedAt = prior.CreatedAt
	m.applyServer(res.Body)
	if m.UpdatedAt.IsUnknown() {
		m.UpdatedAt = prior.UpdatedAt
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *liveSyncScriptResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m liveSyncScriptModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", "/sdk/live-sync-scripts/"+m.ID.ValueString(), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete live_sync_script failed", err.Error())
		}
	}
}

func (r *liveSyncScriptResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}
