// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// guardrailResource manages a guardrail — detection + enforcement rules applied to model
// input or output, referenced by name from application.settings.guardrails.
//
// Hand-modeled from the Smithy model (guardrails.smithy) rather than from observed traffic. CRUD is
// exercised live: TestAccTypedGuardrail creates one and
// re-plans it empty. No import step, so the read path is less covered than the write path.
// The example-insurance application uses no guardrails, so nothing exercises one at conversation
// time — enforcement behavior is unverified, only the resource lifecycle.
//
// Typed except for one field, deliberately: Enforcement.behavior. It is one flat object whose valid
// fields depend on the action (modify: message or prompt, optionally flowId; route: flowId; mask and
// flag: optionally maskChar and maskText), and the service validates the combination. Typing it would
// mean five optional attributes whose rules Terraform could not express, so `behavior_json` stays JSON,
// the same call the evaluation resource made for SamplingConfig.
//
// It is NOT a union. Versions up to 1.1.0 documented `{ modifyBehavior = { message = … } }`, and the
// service rejects that shape: 400 "rules[0].enforcement.behavior.message is required" (verified against
// the live service 2026-12-02). flatBehaviorJSON turns that mistake into a plan-time error.
type guardrailResource struct{ c *client.Client }

func NewGuardrailResource() resource.Resource { return &guardrailResource{} }

var (
	guardrailTriggers  = []string{"input", "output"}
	detectionMethods   = []string{"regex", "keyword", "llmJudge", "conditional"}
	enforcementActions = []string{"mask", "modify", "route", "flag"}
)

type guardrailModel struct {
	ID              types.String         `tfsdk:"id"`
	WorkspaceID     types.String         `tfsdk:"workspace_id"`
	Name            types.String         `tfsdk:"name"`
	Trigger         types.String         `tfsdk:"trigger"`
	Description     types.String         `tfsdk:"description"`
	Active          types.Bool           `tfsdk:"active"`
	IntegrationType types.String         `tfsdk:"integration_type"`
	Rules           []guardrailRuleModel `tfsdk:"rules"`
	// Both Optional+Computed: omitted, each keeps what the service holds. The service fills in modelType
	// on create, and a PATCH without either leaves it alone (measured live 2026-12-31).
	ModelType types.String `tfsdk:"model_type"`
	Fallback  types.Object `tfsdk:"fallback_behavior"` // guardrail_fallback.go
}

type guardrailRuleModel struct {
	ID          types.String          `tfsdk:"id"`
	Name        types.String          `tfsdk:"name"`
	Description types.String          `tfsdk:"description"`
	Active      types.Bool            `tfsdk:"active"`
	Detection   *guardrailDetection   `tfsdk:"detection"`
	Enforcement *guardrailEnforcement `tfsdk:"enforcement"`
	// Both Optional+Computed and keyed on the rule's name: omitted, each keeps what the service holds
	// for the rule of the same name. The service replaces `rules` wholesale on update, so an update
	// that left them out used to erase them (stateModifications measured live 2026-12-22).
	StateModificationsJSON types.String `tfsdk:"state_modifications_json"`
	AnalyticsTags          types.List   `tfsdk:"analytics_tags"`
}

// guardrailRuleInputFields is GuardrailRuleInput in the public SDK model: what a write accepts for one
// rule. A parity test against the public SDK model pins it.
var guardrailRuleInputFields = []string{"id", "name", "detection", "enforcement", "description", "active", "stateModifications", "tags"}

type guardrailDetection struct {
	Method    types.String   `tfsdk:"method"`
	Pattern   types.String   `tfsdk:"pattern"`
	Keywords  []types.String `tfsdk:"keywords"`
	Prompt    types.String   `tfsdk:"prompt"`
	Threshold types.Float64  `tfsdk:"threshold"`
	// ConditionsJSON is Detection.conditions: an OR of up to 10 AND-groups of up to 10 conditions, each
	// the same Condition/Operand shape flows use, with free-form operand values. JSON for the same
	// reason as behavior_json and flow nodes; the service stores it exactly as sent (verified live).
	ConditionsJSON types.String `tfsdk:"conditions_json"`
}

type guardrailEnforcement struct {
	Action       types.String   `tfsdk:"action"`
	Tags         []types.String `tfsdk:"tags"`
	BehaviorJSON types.String   `tfsdk:"behavior_json"`
}

func (r *guardrailResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_guardrail"
}

func (r *guardrailResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A guardrail: detection + enforcement rules applied to model input or output. " +
			"Referenced by **name** from `acxd_application.settings.guardrails`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server-assigned guardrail id (falls back to `name`).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Guardrail name — this is what `application.settings.guardrails` references.",
			},
			"trigger": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "When it runs: `input` (user turn) or `output` (model turn).",
				Validators:          []validator.String{stringOneOf(guardrailTriggers...)},
			},
			"description": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Human description of what the guardrail protects against, max 100 characters.",
			},
			"active": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				// Computed so that removing it says what happens: the service keeps the flag, and the plan
				// used to claim `false -> null` while the guardrail stayed off.
				MarkdownDescription: "Whether the guardrail is enforced. Set false to stage a rule without applying it. " +
					"The service enforces a new guardrail when this is omitted; on an existing one, omitting it keeps the current setting.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"integration_type": schema.StringAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "Integration backing an `llmJudge` detection, when not the managed ACXD one. Omit it to leave the current setting alone.",
				PlanModifiers:       []planmodifier.String{nullOnCreate(), stringplanmodifier.UseStateForUnknown()},
			},
			"model_type": schema.StringAttribute{
				Optional:   true,
				Computed:   true,
				Validators: []validator.String{stringNotEmpty{}},
				// No enum check: models are added often, and the service refuses one it does not support
				// (400 "modelType is not a supported value."), so a list here would only go stale.
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "The model an `llmJudge` detection uses, for example `anthropic.claude-haiku-5-5`. Omitted, the service " +
					"chooses one on create, and an existing guardrail keeps its current model, including one set in the console. " +
					"Changed in place. The service refuses a model it does not support.",
			},
			"fallback_behavior": guardrailFallbackSchema(),
			"rules": schema.ListNestedAttribute{
				Required:            true,
				MarkdownDescription: "One or more rules. Evaluated in order.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{
							Optional: true,
							Computed: true,
							// Pinning a rule id keeps it stable across recreates, the same
							// reasoning as slot_type value_id. Omitted, a rule keeps its id across updates:
							// Update already sends it back (keepUnmodeledKeys), so the plan says so too. Without
							// this, every edit planned it unknown, and a fallback the configuration leaves out
							// planned an update on every run, because Terraform proposes such an object as null
							// and one unknown is then enough to keep the plan from settling.
							PlanModifiers:       []planmodifier.String{keepAssignedStringByKey{key: "name"}},
							MarkdownDescription: "Rule id (UUID). Server-assigned when omitted; pin it to keep references stable.",
						},
						"name": schema.StringAttribute{
							Required:            true,
							MarkdownDescription: "Rule name, max 100 characters.",
							Validators:          []validator.String{stringMaxLen(100)},
						},
						"description": schema.StringAttribute{
							Optional:            true,
							MarkdownDescription: "Human description of this rule, max 100 characters.",
							Validators:          []validator.String{stringMaxLen(100)},
						},
						// Omitted from the request body when unset, so the service's own default
						// stands — hence no framework Default here.
						"active": schema.BoolAttribute{
							Optional:            true,
							MarkdownDescription: "Whether this individual rule is evaluated. Set false to keep a rule in the guardrail without enforcing it; omitted entirely from the request when unset.",
						},
						"state_modifications_json": schema.StringAttribute{
							Optional: true,
							Computed: true,
							MarkdownDescription: "What the rule changes in the conversation state when it fires, as a JSON array " +
								"(`stateModifications` in the API), for example " +
								"`jsonencode([{ type = \"context\", name = \"flagged\", modification = \"set\", value = { type = \"constant\", value = true } }])`. " +
								"`jsonencode([])` clears them. " + guardrailRuleKeepNote,
							PlanModifiers: []planmodifier.String{keepStringByKey{key: "name"}, jsonSemanticEquality{}},
							Validators:    []validator.String{jsonArrayString{}},
						},
						"analytics_tags": schema.ListAttribute{
							Optional:    true,
							Computed:    true,
							ElementType: types.StringType,
							MarkdownDescription: "Analytics tag labels on the rule itself (`tags` in the API, a list of `{ label }`), " +
								"separate from `enforcement.tags`. `[]` clears them. " + guardrailRuleKeepNote,
							PlanModifiers: []planmodifier.List{keepListByKey{key: "name"}},
						},
						"detection": schema.SingleNestedAttribute{
							Required:            true,
							MarkdownDescription: "How the rule detects a match.",
							Attributes: map[string]schema.Attribute{
								"method": schema.StringAttribute{
									Required:            true,
									MarkdownDescription: "`regex`, `keyword`, `llmJudge` or `conditional`.",
									Validators:          []validator.String{stringOneOf(detectionMethods...)},
								},
								"pattern": schema.StringAttribute{
									Optional:            true,
									MarkdownDescription: "Regex, for `method = \"regex\"`. Max 200 characters.",
									Validators:          []validator.String{stringMaxLen(200)},
								},
								"keywords": schema.ListAttribute{
									Optional:            true,
									ElementType:         types.StringType,
									MarkdownDescription: "Keyword list, for `method = \"keyword\"` (max 200 entries).",
								},
								"prompt": schema.StringAttribute{
									Optional:            true,
									MarkdownDescription: "Judge prompt, for `method = \"llmJudge\"`. Max 4000 characters.",
									Validators:          []validator.String{stringMaxLen(4000)},
								},
								"threshold": schema.Float64Attribute{
									Optional:            true,
									MarkdownDescription: "Confidence threshold for `llmJudge`.",
								},
								"conditions_json": schema.StringAttribute{
									Optional: true,
									MarkdownDescription: "Conditions, for `method = \"conditional\"` (required there, and not allowed with " +
										"other methods): a JSON object `{ operator = \"or\", items = [...] }` where each item is " +
										"`{ operator = \"and\", conditions = [...] }` and each condition is " +
										"`{ left = { type, name }, operator, right = { type, value } }`, the same condition shape flows use. " +
										"Up to 10 groups of up to 10 conditions. The rule matches when any group's conditions all hold.",
									PlanModifiers: []planmodifier.String{jsonSemanticEquality{}},
									Validators:    []validator.String{guardrailConditionsJSON{}},
								},
							},
						},
						"enforcement": schema.SingleNestedAttribute{
							Required:            true,
							MarkdownDescription: "What happens on a match.",
							Attributes: map[string]schema.Attribute{
								"action": schema.StringAttribute{
									Required:            true,
									MarkdownDescription: "`mask`, `modify`, `route` or `flag`.",
									Validators:          []validator.String{stringOneOf(enforcementActions...)},
								},
								"tags": schema.ListAttribute{
									Optional:            true,
									ElementType:         types.StringType,
									MarkdownDescription: "Analytics tags applied when the rule fires.",
								},
								"behavior_json": schema.StringAttribute{
									Optional: true,
									// One flat object; see the type comment.
									MarkdownDescription: "What the rule does when it fires, as a JSON object of fields, for " +
										"example `jsonencode({ message = \"…\" })`. The fields depend on `action`: `modify` takes " +
										"`message` or `prompt` (not both) and optionally `flowId`; `route` takes `flowId`; `mask` " +
										"and `flag` optionally take `maskChar` and `maskText`. JSON because which fields are valid " +
										"depends on the action.",
									PlanModifiers: []planmodifier.String{jsonSemanticEquality{}},
									Validators:    []validator.String{flatBehaviorJSON{}},
								},
							},
						},
					},
				},
			},
		},
	}
}

func (r *guardrailResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// ValidateConfig enforces the detection method's required companion field. The service
// would otherwise accept the rule and simply never match, which is the worst outcome: a
// guardrail that looks configured and silently protects nothing.
func (r *guardrailResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var fallback types.Object
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("fallback_behavior"), &fallback)...)
	validateGuardrailFallback(fallback, &resp.Diagnostics)

	// Read `rules` as a list, not into []guardrailRuleModel: a list from a variable, a module input or
	// another resource is unknown during validate and plan, and a Go slice cannot hold that ("Value
	// Conversion Error"). Each check below runs only when the values it reads are known.
	var rules types.List
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("rules"), &rules)...)
	if resp.Diagnostics.HasError() || !isKnown(rules) {
		return
	}
	for i, el := range rules.Elements() {
		rule, ok := el.(types.Object)
		if !ok || !isKnown(rule) {
			continue
		}
		det, ok := rule.Attributes()["detection"].(types.Object)
		if !ok || !isKnown(det) {
			continue
		}
		a := det.Attributes()
		method, _ := a["method"].(types.String)
		pattern, _ := a["pattern"].(types.String)
		keywords, _ := a["keywords"].(types.List)
		prompt, _ := a["prompt"].(types.String)
		conds, _ := a["conditions_json"].(types.String)
		if !isKnown(method) {
			continue
		}
		missing := func(v types.String) bool { return !v.IsUnknown() && (v.IsNull() || v.ValueString() == "") }
		p := path.Root("rules").AtListIndex(i).AtName("detection")
		switch method.ValueString() {
		case "regex":
			if missing(pattern) {
				resp.Diagnostics.AddAttributeError(p.AtName("pattern"), "pattern is required for method = \"regex\"",
					"A regex detection with no pattern never matches, so the guardrail would silently protect nothing.")
			}
		case "keyword":
			if !keywords.IsUnknown() && len(keywords.Elements()) == 0 {
				resp.Diagnostics.AddAttributeError(p.AtName("keywords"), "keywords are required for method = \"keyword\"",
					"A keyword detection with no keywords never matches, so the guardrail would silently protect nothing.")
			}
		case "llmJudge":
			if missing(prompt) {
				resp.Diagnostics.AddAttributeError(p.AtName("prompt"), "prompt is required for method = \"llmJudge\"",
					"An LLM-judge detection needs a prompt describing what to look for.")
			}
		}
		// The service enforces both directions with a 400 at apply time; say it at plan time instead.
		if !conds.IsUnknown() {
			set := !conds.IsNull() && conds.ValueString() != ""
			switch m := method.ValueString(); {
			case m == "conditional" && !set:
				resp.Diagnostics.AddAttributeError(p.AtName("conditions_json"), "conditions_json is required for method = \"conditional\"",
					"A conditional detection with no conditions is rejected by the service: it must have at least one group of conditions.")
			case m != "conditional" && set:
				resp.Diagnostics.AddAttributeError(p.AtName("conditions_json"), "conditions_json is only allowed with method = \"conditional\"",
					fmt.Sprintf("The service rejects conditions on a %q detection. Set method = \"conditional\", or remove conditions_json.", m))
			}
		}
	}
}

// guardrailRuleKeepNote is the shared omit-keeps sentence for a rule's optional fields.
const guardrailRuleKeepNote = "Omitted, it keeps the current value of the rule with the same `name`, including one set in the " +
	"console. Removing it from the configuration stops managing it; set it explicitly to change it."

func (m *guardrailModel) body() (map[string]any, error) {
	rules := make([]any, 0, len(m.Rules))
	for _, rule := range m.Rules {
		out := map[string]any{"name": rule.Name.ValueString()}
		if !rule.ID.IsNull() && !rule.ID.IsUnknown() && rule.ID.ValueString() != "" {
			out["id"] = rule.ID.ValueString()
		}
		if rule.Description.ValueString() != "" {
			out["description"] = rule.Description.ValueString()
		}
		if !rule.Active.IsNull() && !rule.Active.IsUnknown() {
			out["active"] = rule.Active.ValueBool()
		}
		if d := rule.Detection; d != nil {
			det := map[string]any{"method": d.Method.ValueString()}
			if d.Pattern.ValueString() != "" {
				det["pattern"] = d.Pattern.ValueString()
			}
			if kw := tfStrings(d.Keywords); kw != nil {
				det["keywords"] = kw
			}
			if d.Prompt.ValueString() != "" {
				det["prompt"] = d.Prompt.ValueString()
			}
			if !d.Threshold.IsNull() && !d.Threshold.IsUnknown() {
				det["threshold"] = d.Threshold.ValueFloat64()
			}
			if !d.ConditionsJSON.IsNull() && d.ConditionsJSON.ValueString() != "" {
				var c any
				if err := json.Unmarshal([]byte(d.ConditionsJSON.ValueString()), &c); err != nil {
					return nil, fmt.Errorf("rule %q: conditions_json is not valid JSON: %w", rule.Name.ValueString(), err)
				}
				det["conditions"] = c
			}
			out["detection"] = det
		}
		if e := rule.Enforcement; e != nil {
			enf := map[string]any{"action": e.Action.ValueString()}
			if tags := tfStrings(e.Tags); tags != nil {
				enf["tags"] = tags
			}
			if !e.BehaviorJSON.IsNull() && e.BehaviorJSON.ValueString() != "" {
				var b any
				if err := json.Unmarshal([]byte(e.BehaviorJSON.ValueString()), &b); err != nil {
					return nil, fmt.Errorf("rule %q: behavior_json is not valid JSON: %w", rule.Name.ValueString(), err)
				}
				enf["behavior"] = b
			}
			out["enforcement"] = enf
		}
		if sm, ok := knownString(rule.StateModificationsJSON); ok && sm != "" {
			var v any
			if err := json.Unmarshal([]byte(sm), &v); err != nil {
				return nil, fmt.Errorf("rule %q: state_modifications_json is not valid JSON: %w", rule.Name.ValueString(), err)
			}
			out["stateModifications"] = v
		}
		if isKnownSet(rule.AnalyticsTags) {
			labels := make([]any, 0, len(rule.AnalyticsTags.Elements()))
			for _, e := range rule.AnalyticsTags.Elements() {
				if sv, ok := e.(types.String); ok && isKnown(sv) {
					labels = append(labels, map[string]any{"label": sv.ValueString()})
				}
			}
			out["tags"] = labels
		}
		rules = append(rules, out)
	}
	body := map[string]any{
		"name":    m.Name.ValueString(),
		"trigger": m.Trigger.ValueString(),
		"rules":   rules,
	}
	if m.Description.ValueString() != "" {
		body["description"] = m.Description.ValueString()
	}
	if !m.Active.IsNull() && !m.Active.IsUnknown() {
		body["active"] = m.Active.ValueBool()
	}
	if m.IntegrationType.ValueString() != "" {
		body["integrationType"] = m.IntegrationType.ValueString()
	}
	putIfSet(body, "modelType", m.ModelType)
	fb, err := guardrailFallbackToWire(m.Fallback)
	if err != nil {
		return nil, err
	}
	if fb != nil {
		body["fallbackBehavior"] = fb
	}
	return body, nil
}

// resolveServerFields settles what the plan left unknown from a write's response, or null.
func (m *guardrailModel) resolveServerFields(b map[string]any) {
	if m.Active.IsUnknown() {
		m.Active = types.BoolNull()
		if v, ok := b["active"].(bool); ok {
			m.Active = types.BoolValue(v)
		}
	}
	if m.ModelType.IsUnknown() {
		m.ModelType = refreshKeyedString(types.StringNull(), b["modelType"])
	}
	if m.Fallback.IsUnknown() {
		m.Fallback = guardrailFallbackFromWire(types.ObjectNull(guardrailFallbackAttrTypes), b["fallbackBehavior"])
	}
}

func (r *guardrailResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m guardrailModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid guardrail", err.Error())
		return
	}
	res, err := c.Do(ctx, "POST", "/sdk/guardrails", body)
	if err != nil {
		resp.Diagnostics.AddError("Create guardrail failed", err.Error())
		return
	}
	id := firstString(res.Body, "guardrailId", "id", "name")
	if id == "" {
		id = m.Name.ValueString()
	}
	m.ID = types.StringValue(id)
	r.resolveRuleIDs(&m, res.Body)
	m.resolveServerFields(res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// resolveRuleIDs fills each rule's Computed `id` from the response, matching BY NAME rather
// than by index — the service may return rules in its own order, and a positional match
// would then assign one rule's id to another.
func (r *guardrailResource) resolveRuleIDs(m *guardrailModel, body map[string]any) {
	byName := map[string]string{}
	if raw, ok := body["rules"].([]any); ok {
		for _, it := range raw {
			if rm, ok := it.(map[string]any); ok {
				n, _ := rm["name"].(string)
				id, _ := rm["id"].(string)
				if n != "" && id != "" {
					byName[n] = id
				}
			}
		}
	}
	for i := range m.Rules {
		if !m.Rules[i].ID.IsNull() && !m.Rules[i].ID.IsUnknown() && m.Rules[i].ID.ValueString() != "" {
			continue // user pinned it
		}
		if id, ok := byName[m.Rules[i].Name.ValueString()]; ok {
			m.Rules[i].ID = types.StringValue(id)
		} else {
			// Computed attributes must never stay unknown after apply.
			m.Rules[i].ID = types.StringValue("")
		}
	}
}

func (r *guardrailResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m guardrailModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/guardrails/"+m.ID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		// A rejected credential is not drift: fail rather than degrade into the fallback,
		// which would preserve state and report a clean plan on an unread workspace.
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "guardrail "+m.Name.ValueString(), err)
			return
		}
		if res != nil && (res.Status == 400 || res.Status == 403 || res.Status == 405) {
			lr := listFindErr(ctx, c, "/sdk/guardrails", "name", m.Name.ValueString())
			switch lr.found {
			case existsYes:
				m.hydrate(lr.item) // the LIST item is a full object; hydrate or import comes back bare
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			case existsNo:
				resp.State.RemoveResource(ctx)
			case existsUnknown:
				if lr.authDenied() {
					authDenialError(&resp.Diagnostics, "guardrail "+m.Name.ValueString(), lr.err)
					return
				}
				degradedReadWarning(&resp.Diagnostics, "guardrail "+m.Name.ValueString(), err, lr)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			}
			return
		}
		resp.Diagnostics.AddError("Read guardrail failed", err.Error())
		return
	}
	m.hydrate(res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// hydrate copies the server's scalars onto the model. Shared by the normal read and the
// LIST-fallback read so the two paths cannot drift — a bug that shipped once: the fallback
// set state without hydrating, so `terraform import` on a domain with no GET-by-id route
// returned a resource with nothing but its name.
//
// `rules` is intentionally left config-authoritative: the server enriches each rule with
// defaults and its own ordering, and mirroring that would fight the config forever — the
// same reasoning as slot_type value ordering.
func (m *guardrailModel) hydrate(b map[string]any) {
	// Captured BEFORE anything is overwritten: an import read carries no prior state, so `name` is
	// still null. Reading it after the refresh below always says "not an import" — the ordering
	// mistake that made the first attempt at the acxd_role version of this fix no-op.
	isImport := m.Name.IsNull() && m.Rules == nil

	m.Name = refreshOptionalString(m.Name, b["name"])
	m.Trigger = refreshOptionalString(m.Trigger, b["trigger"])
	m.Description = refreshOptionalString(m.Description, b["description"])
	m.IntegrationType = refreshOptionalString(m.IntegrationType, b["integrationType"])
	m.ModelType = refreshKeyedString(types.StringNull(), b["modelType"])
	m.Fallback = guardrailFallbackFromWire(m.Fallback, b["fallbackBehavior"])
	if v, ok := b["active"].(bool); ok {
		m.Active = types.BoolValue(v)
	}

	// IMPORT EXCEPTION for `rules`, which hydrate otherwise never touches at all.
	//
	// In steady state `rules` is config-authoritative: the service reshapes and re-orders them, and
	// refreshing would produce diffs no apply can settle. On import there is no config, so state came
	// back with no rules and no `active` at all.
	//
	// THE ACTUAL CONSEQUENCE, stated precisely rather than dramatically. `rules` is Required, so a
	// config always declares them and an apply would re-send whatever the config says — it would not
	// silently strip enforcement. What import produced was STATE THAT DID NOT MATCH REALITY: a
	// spurious "will be updated in-place" on the first plan after adopting a guardrail, listing every
	// rule as new. That is a correctness bug in the import path and it is what ImportStateVerify
	// exists to catch, but it is not privilege loss, and an earlier draft of this comment said it was.
	//
	// The general rule this case taught: a gated refresh is harmful in proportion to whether the WRITE
	// is gated the same way. `acxd_workspace.tags` gates both (hydrate skips them, body omits them), so
	// import not recovering tags costs nothing — the service keeps them. Here only the read was gated.
	//
	// FOUND BY ADDING AN IMPORT STEP to TestAccTypedGuardrail. It is the FOURTH instance of this same
	// defect — analytics_tag returned only its name, programmatic_user lost its union variant, role
	// dropped every permission, and now this. The pattern is always "refresh only what the config
	// declared", which is correct in steady state and wrong on import, and it is invisible until
	// something imports the resource and re-plans it.
	if isImport {
		if raw, ok := b["rules"].([]any); ok {
			m.Rules = hydrateGuardrailRules(raw)
		}
	}
}

// hydrateGuardrailRules converts the wire form of a rule list. Only used on import: see hydrate.
func hydrateGuardrailRules(raw []any) []guardrailRuleModel {
	out := make([]guardrailRuleModel, 0, len(raw))
	for _, it := range raw {
		rm, ok := it.(map[string]any)
		if !ok {
			continue
		}
		one := guardrailRuleModel{
			ID:          dsString(rm, "id"),
			Name:        dsString(rm, "name"),
			Description: dsString(rm, "description"),
			Active:      types.BoolNull(),
		}
		if v, ok := rm["active"].(bool); ok {
			one.Active = types.BoolValue(v)
		}
		if d, ok := rm["detection"].(map[string]any); ok {
			one.Detection = &guardrailDetection{
				Method:    dsString(d, "method"),
				Pattern:   dsString(d, "pattern"),
				Prompt:    dsString(d, "prompt"),
				Threshold: types.Float64Null(),
			}
			if f, ok := d["threshold"].(float64); ok {
				one.Detection.Threshold = types.Float64Value(f)
			}
			one.Detection.Keywords = stringsFromAny(d["keywords"])
			one.Detection.ConditionsJSON = dsJSONString(d, "conditions")
		}
		if e, ok := rm["enforcement"].(map[string]any); ok {
			one.Enforcement = &guardrailEnforcement{
				Action: dsString(e, "action"),
				Tags:   stringsFromAny(e["tags"]),
				// behavior is a UNION; kept as JSON here for the same reason the resource does.
				BehaviorJSON: dsJSONString(e, "behavior"),
			}
		}
		one.StateModificationsJSON = dsJSONString(rm, "stateModifications")
		one.AnalyticsTags = ruleTagLabels(rm["tags"])
		out = append(out, one)
	}
	return out
}

// ruleTagLabels converts a rule's wire `tags` ([{label}]) to its labels, or null when absent.
func ruleTagLabels(v any) types.List {
	raw, ok := v.([]any)
	if !ok {
		return types.ListNull(types.StringType)
	}
	vals := make([]attr.Value, 0, len(raw))
	for _, e := range raw {
		if m, ok := e.(map[string]any); ok {
			if l, ok := m["label"].(string); ok {
				vals = append(vals, types.StringValue(l))
			}
		}
	}
	return types.ListValueMust(types.StringType, vals)
}

// stringsFromAny converts a wire string list, returning nil when absent so an omitted list stays
// omitted rather than becoming an empty one the config never wrote.
func stringsFromAny(v any) []types.String {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]types.String, 0, len(raw))
	for _, e := range raw {
		if s, ok := e.(string); ok {
			out = append(out, types.StringValue(s))
		}
	}
	return out
}

func (r *guardrailResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m guardrailModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid guardrail", err.Error())
		return
	}
	// `id` is Computed, so the PLAN value can be unknown — take the server-assigned id from
	// STATE (the same bug class that made three other resources PATCH an empty path).
	var prior guardrailModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := prior.ID.ValueString()
	if id == "" {
		id = m.Name.ValueString()
	}
	// The service replaces `rules` wholesale, so read what it holds first and carry over the fields of
	// each rule this provider does not model. `description` is left out on purpose to clear it, so it
	// is never carried over. A failed read fails the update rather than risk erasing them.
	held, err := currentGuardrail(ctx, c, id, prior.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Update guardrail failed",
			"Could not read the guardrail before updating it, and an update without that read would erase "+
				"rule fields this provider does not manage. "+err.Error())
		return
	}
	if heldRules, ok := held["rules"].([]any); ok {
		out, _ := body["rules"].([]any)
		keepUnmodeledKeys(out, heldRules, "name", guardrailRuleInputFields, "description")
	}
	clearRemovedString(body, "description", m.Description, prior.Description)
	res, err := c.Do(ctx, "PATCH", "/sdk/guardrails/"+id, body)
	if err != nil {
		resp.Diagnostics.AddError("Update guardrail failed", err.Error())
		return
	}
	m.ID = types.StringValue(id)
	var written map[string]any
	if res != nil {
		written = res.Body
		r.resolveRuleIDs(&m, written)
	}
	m.resolveServerFields(written)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// currentGuardrail reads the guardrail an update is about to replace, through the same LIST fallback
// Read uses where the GET-by-id route is refused.
func currentGuardrail(ctx context.Context, c *client.Client, id, name string) (map[string]any, error) {
	res, err := c.Do(ctx, "GET", "/sdk/guardrails/"+id, nil)
	if err == nil {
		return res.Body, nil
	}
	if res != nil && (res.Status == 400 || res.Status == 403 || res.Status == 405) {
		lr := listFindErr(ctx, c, "/sdk/guardrails", "name", name)
		if lr.found == existsYes {
			return lr.item, nil
		}
		if lr.err != nil {
			return nil, lr.err
		}
		return nil, fmt.Errorf("guardrail %q not found in the guardrail list", name)
	}
	return nil, err
}

func (r *guardrailResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m guardrailModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", "/sdk/guardrails/"+m.ID.ValueString(), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete guardrail failed", err.Error())
		}
	}
}

func (r *guardrailResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// flatBehaviorJSON rejects the wrapped shape `{ modifyBehavior = { … } }` that versions up to 1.1.0
// documented. The service answers it with a 400 that names a missing field rather than the wrapper,
// so say what to write instead. Anything else is left to the service, which knows the rules per action.
// jsonArrayString accepts a JSON array and nothing else. Null and unknown pass.
type jsonArrayString struct{}

func (jsonArrayString) Description(context.Context) string { return "must be a JSON array" }

func (v jsonArrayString) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (jsonArrayString) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	var arr []any
	if err := json.Unmarshal([]byte(req.ConfigValue.ValueString()), &arr); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Not a JSON array",
			"Expected a JSON array, for example jsonencode([...]): "+err.Error())
	}
}

type flatBehaviorJSON struct{}

func (flatBehaviorJSON) Description(context.Context) string {
	return "must be the behavior fields themselves, not wrapped in a per-action key"
}

func (v flatBehaviorJSON) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (flatBehaviorJSON) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	var obj map[string]any
	if json.Unmarshal([]byte(req.ConfigValue.ValueString()), &obj) != nil {
		return // not an object; the request builder reports invalid JSON
	}
	for _, k := range []string{"modifyBehavior", "routeBehavior", "maskBehavior", "flagBehavior"} {
		if inner, ok := obj[k]; ok {
			hint := `jsonencode({ message = "…" })`
			if m, ok := inner.(map[string]any); ok && len(m) > 0 {
				if b, err := json.Marshal(m); err == nil {
					hint = string(b)
				}
			}
			resp.Diagnostics.AddAttributeError(req.Path, "behavior_json is wrapped in "+k,
				fmt.Sprintf("Put the behavior fields directly in behavior_json, without the %q wrapper: %s. "+
					"Earlier documentation showed the wrapper, but the service rejects it.", k, hint))
			return
		}
	}
}

// guardrailConditionsJSON checks the outer shape of conditions_json at plan time: an object with an
// operator and 1 to 10 groups, each with an operator and 1 to 10 conditions. The service checks the
// conditions themselves; this catches the structural mistakes that would otherwise surface as a 400.
type guardrailConditionsJSON struct{}

func (guardrailConditionsJSON) Description(context.Context) string {
	return "must be a JSON object with an operator and 1 to 10 groups of 1 to 10 conditions"
}

func (v guardrailConditionsJSON) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (guardrailConditionsJSON) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() || req.ConfigValue.ValueString() == "" {
		return
	}
	fail := func(detail string) {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid conditions_json", detail+
			` Expected { operator = "or", items = [{ operator = "and", conditions = [{ left = {...}, operator = "eq", right = {...} }] }] }.`)
	}
	var top map[string]any
	if err := json.Unmarshal([]byte(req.ConfigValue.ValueString()), &top); err != nil {
		fail("conditions_json must be a JSON object: " + err.Error() + ".")
		return
	}
	if op, _ := top["operator"].(string); op == "" {
		fail("The top level needs an operator.")
		return
	}
	items, _ := top["items"].([]any)
	if len(items) == 0 || len(items) > 10 {
		fail(fmt.Sprintf("items must hold 1 to 10 groups, got %d.", len(items)))
		return
	}
	for i, it := range items {
		g, _ := it.(map[string]any)
		if op, _ := g["operator"].(string); op == "" {
			fail(fmt.Sprintf("Group %d needs an operator.", i+1))
			return
		}
		conds, _ := g["conditions"].([]any)
		if len(conds) == 0 || len(conds) > 10 {
			fail(fmt.Sprintf("Group %d must hold 1 to 10 conditions, got %d.", i+1, len(conds)))
			return
		}
	}
}
