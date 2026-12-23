// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// flowResource manages an ACXD flow.
//
// Encoded gotchas:
// - `nodes` and `slot_types` are ForceNew: a PATCH corrupts the build-time
// conversation tree, so any change deletes + recreates the flow (mirrors
// nlxapply's REPLACE). This is enforced with RequiresReplace plan modifiers.
// - `description`, `ai_description`, `untrained`, `main_language_code` and
// `language_codes` are PATCHable. The scalars used to be create-only, so changing one
// applied clean and altered nothing; a live probe confirmed a scalar-only PATCH
// persists and leaves the node tree intact, and live PATCHes carrying aiDescription
// and languageCodes stuck the same way.
// - Read refreshes every PATCHable attribute and slot_types on every read, and
// nodes_json on import: a refresh is only useful where an apply can settle the diff it
// produces.
// - A replacement creates the new flow from configuration alone, so ModifyPlan
// (flow_plan.go) refuses one that would reset a value the configuration does not set:
// an AI description, extra languages, `untrained`, `main_language_code` or a slot's
// `sensitive`. It cannot see a replacement Terraform forces with no change to the flow
// (`-replace`, `replace_triggered_by`, a taint); flow_plan.go says why.
// - Create never deletes a flow that held the id before it: it proves the id free before
// each POST and deletes only what its own failed POST may have left (flow_create.go,
// which also states the residual race the check cannot close).
// - nodes are normalized on write: messages:[] + modalities:{} on every node,
// messageId on every message (client.NormalizeNodes).
//
// slot_types being first-class on the flow is itself the fix for the
// user_choice elicitation bug: a user_choice node can only elicit
// if its slot is declared at flow level.
type flowResource struct {
	c *client.Client
}

func NewFlowResource() resource.Resource { return &flowResource{} }

type slotTypeModel struct {
	Name      types.String `tfsdk:"name"`
	Type      types.String `tfsdk:"type"`
	Sensitive types.Bool   `tfsdk:"sensitive"`
	// AIDescription is what a generative journey reads to know what to capture into the slot.
	AIDescription types.String `tfsdk:"ai_description"`
	// Regex and Examples are keyed on the slot's name like AIDescription. They used to be sent as
	// nothing and [] on every create, so a replacement erased them (flow_fields.go).
	Regex    types.String `tfsdk:"regex"`
	Examples types.List   `tfsdk:"examples"`
}

type flowModel struct {
	ID           types.String    `tfsdk:"id"`
	WorkspaceID  types.String    `tfsdk:"workspace_id"`
	FlowID       types.String    `tfsdk:"flow_id"`
	Description  types.String    `tfsdk:"description"`
	Untrained    types.Bool      `tfsdk:"untrained"`
	MainLanguage types.String    `tfsdk:"main_language_code"`
	SlotTypes    []slotTypeModel `tfsdk:"slot_types"`
	NodesJSON    types.String    `tfsdk:"nodes_json"`

	// types.List rather than []types.String for the reason resource_knowledge_base.go gives for its
	// own language_codes: Optional and Computed together mean an omitted list arrives UNKNOWN, and a
	// Go slice cannot hold that.
	AIDescription types.String `tfsdk:"ai_description"`
	LanguageCodes types.List   `tfsdk:"language_codes"`

	// See flow_fields.go: refreshed on read, kept when omitted, changed in place, and guarded on
	// replacement.
	Metadata         types.Object `tfsdk:"metadata"`
	ContextVariables types.List   `tfsdk:"context_variables"`
	MCPJSON          types.String `tfsdk:"mcp_json"`
}

func (r *flowResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_flow"
}

// Schema declares acxd_flow.
//
// THE UseStateForUnknown MODIFIERS on `untrained`, `main_language_code`, `ai_description`,
// `language_codes` and each slot's `sensitive` are what keep an in-place edit in place. The
// framework (v1.15.0, fwserver PlanResourceChange) marks every Computed attribute whose config is
// null as unknown whenever the proposed state differs from the prior one, nested attributes
// included, and does it before any plan modifier runs. Without the modifier:
//
//   - `untrained` and `main_language_code` planned "(known after apply)" on every in-place edit, and
//     applyComputed then wrote true and en-US into state whatever the service held.
//   - a slot whose `sensitive` is omitted went unknown inside a known list. A list attribute's own
//     modifiers run before its nested attributes' modifiers, so listRequiresReplace saw a change, and
//     the final plan still differed from state, so a description edit replaced the flow.
//
// With the modifier the final plan equals state, and core drops the replace path: Terraform core
// drops any RequiresReplace path whose final planned value equals the prior one.
func (r *flowResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An ACXD flow. `description`, `ai_description`, `untrained`, `main_language_code` and `language_codes` are changed in place by a `PATCH`; `nodes_json` and `slot_types` force replacement, because sending nodes corrupts the build-time conversation tree, and `flow_id` and `workspace_id` force it because they identify the flow. " +
			"A replacement creates the new flow from this configuration alone, so a plan that would replace a flow and reset a value this configuration does not set (its AI description, languages beyond the main one, `untrained`, `main_language_code`, or a slot's `sensitive` or `ai_description`) fails and prints the lines to add. " +
			"`terraform apply -replace`, a `replace_triggered_by` trigger and a tainted flow bypass that check, because Terraform forces those replacements without a change the provider can see, and their plan shows each reset instead. A trigger repeats its replacement on every change, auto-approved runs included, so declare `ai_description` and `language_codes` on any flow that uses `replace_triggered_by`. " +
			"`create_before_destroy` works only for a replacement that also changes `flow_id` or `workspace_id`: otherwise the new flow needs the id the old one still holds, so its create is refused with `Flow \"<id>\" already exists` and the old flow is left in place. That includes a flow that inherits `create_before_destroy`: Terraform applies it to every resource that a resource setting it depends on, such as the flows an `acxd_application` with it lists. " +
			"A `user_input`, `user_choice` or `intent_capture` node waits for the customer only when none of its edges match: an edge with no conditions is followed at once, so the node never waits, and a plan warns about one. " +
			"A waiting node reached partway through a turn that already has a reply, after a redirect for example, sees that reply too and would act on it instead of asking. To make it wait there, store the reply in a context variable on a node before it, with a state modification whose value is `{ type = \"system\", name = \"System.utterance\" }`, and give each of its edges the condition that `System.utterance` is `neq` that context variable. The main menu in `examples/full` does this. " +
			"Nodes are normalized on write (messages/modalities/messageId).",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `flow_id`.",
				// Without UseStateForUnknown a Computed id re-plans as "known after
				// apply" on EVERY plan, producing a phantom in-place diff that never
				// converges (`id = "exampleMainMenu" -> (known after apply)` even though
				// the value is unchanged). The id is deterministic, so keep the known
				// state value.
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"flow_id": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Alpha id, 3–64 chars (e.g. `exampleAuthenticateUser`). **Alphabetic " +
					"only** — a digit anywhere is rejected.\n\n" +
					"**Changing it replaces the flow**, and a flow is referenced by id from " +
					"`acxd_application.settings.default_flows` and from other flows' nodes. " +
					"Those references are strings the service does not rewrite, so renaming a flow in place will " +
					"break every caller that names the old id. Rename deliberately, and update the referrers in the " +
					"same apply.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"description": schema.StringAttribute{Optional: true, MarkdownDescription: "Human description. Changed in place by a `PATCH`. Refreshed on read, so a console edit shows up in `terraform plan`."},
			"ai_description": schema.StringAttribute{
				Optional: true,
				Computed: true,
				// In place only, deliberately: changing the AI description must never re-create a
				// flow, and clearing one is refused at plan time instead (ModifyPlan), because the API
				// acknowledges a clear and ignores it. No length validator: the limit lives in the
				// Smithy model, which is not in this repo.
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "The flow's AI description. The ACXD console's Routing panel says a flow is matched to a user's utterance by this text. " +
					"Sent on create and changed in place by a `PATCH`; refreshed on read, so a console edit shows up in `terraform plan`, and filled in by `terraform import`. " +
					"Omit it to leave the flow's current AI description alone. " +
					"ACXD cannot clear an AI description in place (a `PATCH` with `\"\"` or `null` succeeds and changes nothing), so `\"\"` means \"create this flow without one\": it applies when the flow is created or replaced, and on a flow that already has one it fails at plan time rather than report a change that did not happen. " +
					"A replacement creates the new flow from configuration alone, so a plan that would replace a flow with an AI description this configuration does not set fails and prints the line to add. " +
					"A replacement forced by `terraform apply -replace`, `replace_triggered_by` or a taint is not seen by that check, so declare `ai_description` on any flow that uses `replace_triggered_by`.",
			},
			// None of the Optional+Computed attributes that follow carries a schema Default, and that
			// is deliberate: a default is re-applied on EVERY plan where the config is silent,
			// overriding the prior state value. An imported console-built flow is trained
			// (`untrained = false`), so a default would plan `untrained = true`, and Update would PATCH
			// it, changing the flow at the service although the configuration never asked for that.
			// UseStateForUnknown keeps the state value on an in-place plan instead (see the note on
			// Schema), ModifyPlan shows the create defaults in the plan of a new flow, and body() sends
			// the same flowDefault* constants.
			"untrained": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Skip Lex NLU training for a clean build. Defaults to true on create, shown in the plan; omitted on an existing flow, it keeps the flow's current value. Changed in place by a scalar `PATCH` that leaves the node tree untouched. Whether an application containing a retrained flow then BUILDS correctly is not yet verified. NOTE: on an untrained flow, built-in slot types (NLX.Date/NLX.Number) do not capture — use NLX.AlphaNumeric + server-side normalize.",
			},
			"main_language_code": schema.StringAttribute{
				Optional: true, Computed: true,
				// Checked against the enum because a case slip (`en-us`) is the likely mistake, and
				// this check is the only guard against one: the service would otherwise be the first
				// to see the value.
				Validators:    []validator.String{stringOneOf(sdkLanguageCodes...)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Primary language. Defaults to `en-US` on create, shown in the plan; omitted on an existing flow, it keeps the flow's current value. " +
					"Changed in place by a `PATCH` that also sends `languageCodes`: when `language_codes` is omitted, the new main language replaces the old one in the flow's languages unless they already include it, so the other languages are kept.",
			},
			"language_codes": schema.ListAttribute{
				Optional:    true,
				Computed:    true,
				ElementType: types.StringType,
				Validators:  []validator.List{languageCodeMembers{}, flowLanguageCodesShape{}},
				// Membership in main_language_code is checked by ValidateConfig and ModifyPlan, which
				// can see both attributes; a list validator sees only the list. languageCodesSameMembers
				// keeps a reorder alone from planning an update and sending a PATCH (see its note).
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown(), languageCodesSameMembers{}},
				MarkdownDescription: "Every language the flow serves, `main_language_code` included, e.g. `[\"en-US\", \"fr-CA\"]`. " +
					"Each entry must be a member of the SDK's LanguageCode enum, checked at plan time, and the list must not be empty, must not repeat a code, and must include `main_language_code`. " +
					"Sent on create and changed in place by a `PATCH` that carries `mainLanguageCode` with it; refreshed on read and filled in by `terraform import`. " +
					"Omitted, it is `[main_language_code]` on create and keeps the flow's current languages afterwards; changing `main_language_code` then puts the new main language in place of the old one, unless the list already includes it, and keeps every other language. " +
					"Order is not significant: a list holding the flow's codes in another order plans no change. " +
					"A replacement creates the new flow from configuration alone, so a plan that would replace a flow serving languages this configuration does not set fails and prints the line to add. " +
					"A replacement forced by `terraform apply -replace`, `replace_triggered_by` or a taint is not seen by that check, so declare `language_codes` on any flow that uses `replace_triggered_by`. " +
					"This sets the flow's language codes only: translated message text lives in the workspace translation table, which this resource does not manage.",
			},
			"metadata": schema.SingleNestedAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Where the flow sits in the console: its folder `path` and its `tags`. Changed in place by a `PATCH`; " +
					"refreshed on read, so a console edit shows up in `terraform plan`, and filled in by `terraform import`. " +
					"Omit it to leave the flow's current metadata alone. Once declared, it sets both fields: one it leaves out is cleared, and `metadata = {}` clears both. " + flowFieldReplaceNote("metadata"),
				Attributes: map[string]schema.Attribute{
					"path": schema.StringAttribute{Optional: true, MarkdownDescription: "Folder path, e.g. `support/billing`."},
					"tags": schema.ListAttribute{Optional: true, ElementType: types.StringType, MarkdownDescription: "Tags, up to 5."},
				},
			},
			"context_variables": schema.ListNestedAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Context variables the flow declares, each a `name` and a `type` (`text`, `number` or `boolean`). " +
					"Changed in place by a `PATCH`, refreshed on read and filled in by `terraform import`. " +
					"Omit it to leave the flow's current context variables alone; `[]` sends none. " + flowFieldReplaceNote("context_variables"),
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{Required: true, MarkdownDescription: "Variable name."},
						"type": schema.StringAttribute{Required: true, MarkdownDescription: "`text`, `number` or `boolean`.",
							Validators: []validator.String{stringOneOf(flowContextVariableTypes...)}},
					},
				},
			},
			"mcp_json": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown(), jsonSemanticEquality{}},
				MarkdownDescription: "The flow's MCP configuration as a JSON object (`mcp` in the API): `input` and `output`, each " +
					"`{ name, schema }` with a JSON schema. JSON because the schemas are free-form. Changed in place by a `PATCH`, " +
					"refreshed on read and filled in by `terraform import`. Omit it to leave the current configuration alone. " +
					flowFieldReplaceNote("mcp_json"),
			},
			"nodes_json": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "UUID→node map as JSON. ForceNew. Normalized on write. Compared semantically (key order / whitespace insensitive) so the SDK's own key ordering doesn't force a spurious replace after `terraform import`.",
				// order matters: settle semantic equality FIRST, so RequiresReplace only
				// sees a genuine content change (not the SDK's key reordering).
				PlanModifiers: []planmodifier.String{jsonSemanticEquality{}, stringplanmodifier.RequiresReplace()},
			},
			"slot_types": schema.ListNestedAttribute{
				Optional:            true,
				MarkdownDescription: "Flow-level slot declarations. ForceNew. Required for `user_choice` elicitation.",
				PlanModifiers:       []planmodifier.List{listRequiresReplace{}},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"name": schema.StringAttribute{
							Required:            true,
							MarkdownDescription: "Slot name the flow's nodes elicit into; a `user_choice` node can only elicit a slot declared here. Alphabetic only, 3–30 chars.",
						},
						"type": schema.StringAttribute{Required: true, MarkdownDescription: "e.g. NLX.AlphaNumeric, NLX.Date, or a custom slot-type name (name==type)."},
						"ai_description": schema.StringAttribute{
							Optional: true,
							Computed: true,
							// Matched by slot NAME, not list position, so reordering the list cannot
							// hand one slot another's text.
							PlanModifiers: []planmodifier.String{slotAIDescriptionFromState{}},
							MarkdownDescription: "The slot's AI description, which a generative journey reads to know what to capture. " +
								"Filled in by `terraform import`. Omit it to keep the current value of the slot with the same name; " +
								"`\"\"` creates the slot without one. A replacement creates the new flow from configuration alone, " +
								"so a plan that would replace a flow with a slot description this configuration does not set fails " +
								"and names the slot.",
						},
						"regex": schema.StringAttribute{
							Optional:            true,
							Computed:            true,
							Validators:          []validator.String{stringMaxLen(300)},
							PlanModifiers:       []planmodifier.String{keepStringByKey{key: "name"}},
							MarkdownDescription: "A regular expression the captured value must match, max 300 characters. " + flowSlotKeepNote,
						},
						"examples": schema.ListAttribute{
							Optional:            true,
							Computed:            true,
							ElementType:         types.StringType,
							PlanModifiers:       []planmodifier.List{keepListByKey{key: "name"}},
							MarkdownDescription: "Example values for the slot. " + flowSlotKeepNote,
						},
						"sensitive": schema.BoolAttribute{
							Optional: true,
							Computed: true,
							// No schema Default, deliberately. `slot_types` is ForceNew, and a
							// default overrides the prior state value whenever the config is
							// silent — so an imported flow whose slot is `sensitive = true`
							// would plan false, change the list, and REPLACE a live flow. The
							// write path resolves the value instead (body() sends false), and
							// UseStateForUnknown keeps the state value on an in-place plan (see
							// the note on Schema for why that is not optional).
							PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
							MarkdownDescription: "Whether the captured value is redacted in transcripts and logs. Omitting it writes `false` on create and keeps the current value on an existing flow.",
						},
					},
				},
			},
		},
	}
}

func (r *flowResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// mainLanguageToSend is the main language a create sends: the planned value, or the default.
func (m *flowModel) mainLanguageToSend() string {
	if isKnown(m.MainLanguage) && m.MainLanguage.ValueString() != "" {
		return m.MainLanguage.ValueString()
	}
	return flowDefaultMainLanguage
}

// languageCodesToSend is the language list a create sends: the planned list, or the main language
// alone, which is all a create could send before `language_codes` existed.
func (m *flowModel) languageCodesToSend() []string {
	if codes := listStringValues(m.LanguageCodes); len(codes) > 0 {
		return codes
	}
	return []string{m.mainLanguageToSend()}
}

// body is the create request. A configuration that sets neither `ai_description` nor
// `language_codes` sends exactly the body it sent before both existed.
func (m *flowModel) body() (map[string]any, error) {
	var nodes map[string]any
	if err := json.Unmarshal([]byte(m.NodesJSON.ValueString()), &nodes); err != nil {
		return nil, fmt.Errorf("nodes_json is not a valid JSON object: %w", err)
	}
	nodes = client.NormalizeNodes(nodes) // returns a new map (non-UUID keys are remapped)

	untrained := flowDefaultUntrained
	if isKnown(m.Untrained) {
		untrained = m.Untrained.ValueBool()
	}
	slots := make([]any, 0, len(m.SlotTypes))
	for _, s := range m.SlotTypes {
		sensitive := flowDefaultSensitive
		if isKnown(s.Sensitive) {
			sensitive = s.Sensitive.ValueBool()
		}
		examples := []any{}
		if isKnown(s.Examples) {
			examples = listStrings(s.Examples)
		}
		slot := map[string]any{
			"name":      s.Name.ValueString(),
			"type":      s.Type.ValueString(),
			"sensitive": sensitive,
			"examples":  examples,
		}
		putIfSet(slot, "aiDescription", s.AIDescription)
		putIfSet(slot, "regex", s.Regex)
		slots = append(slots, slot)
	}
	codes := m.languageCodesToSend()
	languageCodes := make([]any, 0, len(codes))
	for _, c := range codes {
		languageCodes = append(languageCodes, c)
	}
	out := map[string]any{
		"flowId":           m.FlowID.ValueString(),
		"untrained":        untrained,
		"mainLanguageCode": m.mainLanguageToSend(),
		"languageCodes":    languageCodes,
		"description":      m.Description.ValueString(),
		"slotTypes":        slots,
		"nodes":            nodes,
	}
	// Sent only when set: the service accepts aiDescription on create (verified live), and an
	// absent key is what every create sent before the attribute existed.
	putIfSet(out, "aiDescription", m.AIDescription)
	if md := flowMetadataToWire(m.Metadata); md != nil {
		out["metadata"] = md
	}
	if cv := flowContextVariablesToWire(m.ContextVariables); cv != nil {
		out["contextVariables"] = cv
	}
	mcp, err := flowMCPToWire(m.MCPJSON)
	if err != nil {
		return nil, err
	}
	if mcp != nil {
		out["mcp"] = mcp
	}
	return out, nil
}

// flowFieldReplaceNote is the replacement sentence the flow-level fields share.
func flowFieldReplaceNote(attr string) string {
	return "A replacement creates the new flow from configuration alone, so a plan that would replace a flow holding a `" +
		attr + "` this configuration does not set fails and prints the line to add. `terraform apply -replace`, " +
		"`replace_triggered_by` and a taint bypass that check, so declare it on any flow that uses `replace_triggered_by`."
}

// flowSlotKeepNote is the omit-keeps sentence for a slot's regex and examples.
const flowSlotKeepNote = "Omit it to keep the current value of the slot with the same name, which a refresh and " +
	"`terraform import` fill in. A replacement creates the new flow from configuration alone, so a plan that would " +
	"replace a flow whose slot holds one this configuration does not set fails and names the slot."

func (r *flowResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m flowModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid flow", err.Error())
		return
	}
	// Serialized with a retry on the failures concurrent creates produce, so callers need no
	// -parallelism=1. Each attempt is createFlowOnce, which proves the id free before it POSTs, reads
	// the id after a 409, and deletes only what its own failed POST may have left.
	id := m.FlowID.ValueString()
	ws := resolveWorkspaceID(c, m.WorkspaceID)
	var at flowAttempts
	err = serializedCreate(ctx, "acxd_flow."+id, func() error {
		at.n++
		return createFlowOnce(ctx, c, id, body, &at)
	})
	var exists *flowExistsError
	if errors.As(err, &exists) {
		resp.Diagnostics.AddAttributeError(path.Root("flow_id"), fmt.Sprintf("Flow %q already exists", id),
			exists.detail(ws.ValueString()))
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Create flow failed", err.Error())
		return
	}
	// Settle what the plan left unknown from what was sent. Known planned values are written to
	// state verbatim, never values from the response, so a server that reorders languageCodes
	// cannot cause "inconsistent result after apply"; the next refresh reconciles membership.
	if m.AIDescription.IsUnknown() {
		m.AIDescription = types.StringNull()
	}
	if m.LanguageCodes.IsUnknown() {
		m.LanguageCodes = stringListValue(m.languageCodesToSend())
	}
	r.applyComputed(&m)
	m.WorkspaceID = ws
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// refreshSlotTypes replaces m.SlotTypes from a server response, whenever the response reports on
// slot declarations at all.
//
// An explicit `"slotTypes": null` means the flow HAS none, and must clear state rather than be
// skipped — that is precisely the case that used to be invisible: the type assertion to []any fails
// on nil, so a "reported but empty" response left a stale non-empty state value in place.
func (m *flowModel) refreshSlotTypes(body map[string]any) {
	raw, reported := body["slotTypes"]
	if !reported {
		return
	}
	sts, _ := raw.([]any) // nil for an explicit null → out stays empty → state cleared
	out := make([]slotTypeModel, 0, len(sts))
	for _, it := range sts {
		sm, ok := it.(map[string]any)
		if !ok {
			continue
		}
		name, _ := sm["name"].(string)
		typ, _ := sm["type"].(string)
		sens, _ := sm["sensitive"].(bool)
		prior, _ := slotByName(m.SlotTypes, name)
		out = append(out, slotTypeModel{
			AIDescription: refreshSlotAIDescription(slotAIDescription(m.SlotTypes, name), sm["aiDescription"]),
			Name:          types.StringValue(name),
			Type:          types.StringValue(typ),
			Sensitive:     types.BoolValue(sens),
			Regex:         refreshKeyedString(prior.Regex, sm["regex"]),
			Examples:      refreshKeyedList(prior.Examples, sm["examples"]),
		})
	}
	if len(out) == 0 {
		m.SlotTypes = nil // null, not [], so it matches an absent config block
		return
	}
	m.SlotTypes = out
}

// slotAIDescription returns the named slot's ai_description, or null.
func slotAIDescription(slots []slotTypeModel, name string) types.String {
	for _, s := range slots {
		if s.Name.ValueString() == name {
			return s.AIDescription
		}
	}
	return types.StringNull()
}

// refreshSlotAIDescription settles a slot's ai_description from a flow record. Unset at the service
// reads as null, except that a configured "" already means unset and is kept.
func refreshSlotAIDescription(prior types.String, v any) types.String {
	if s, ok := v.(string); ok && s != "" {
		return types.StringValue(s)
	}
	if isKnown(prior) && prior.ValueString() == "" {
		return prior
	}
	return types.StringNull()
}

// slotAIDescriptionFromState plans an omitted slot description as the value the slot of the same
// name holds now. Without it the attribute is unknown inside a known list whenever anything else in
// the resource changes, which listRequiresReplace reads as a change to slot_types.
type slotAIDescriptionFromState struct{}

func (slotAIDescriptionFromState) Description(context.Context) string {
	return "Keeps the description of the slot with the same name."
}

func (m slotAIDescriptionFromState) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (slotAIDescriptionFromState) PlanModifyString(ctx context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.State.Raw.IsNull() || !req.ConfigValue.IsNull() {
		return // create, or the configuration says
	}
	var name types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, req.Path.ParentPath().AtName("name"), &name)...)
	if resp.Diagnostics.HasError() || !isKnown(name) {
		return
	}
	resp.PlanValue = slotAIDescription(flowSlots(ctx, req.State), name.ValueString())
}

// refreshAIDescription settles ai_description from a flow record.
//
// GET omits aiDescription exactly when it is unset (the live key set: flowId, description,
// aiDescription when set, untrained, mainLanguageCode, languageCodes, slotTypes, nodes, metadata,
// saveId, createdAt, updatedAt, updatedBy), so absence is information here. refreshOptionalString
// treats absence as no information, and would hide a console-side removal. A body without flowId is
// not a flow record at all, so it carries no information and the prior is kept.
func refreshAIDescription(prior types.String, body map[string]any) types.String {
	if body == nil {
		return prior
	}
	if _, isFlow := body["flowId"]; !isFlow {
		return prior
	}
	if s, ok := body["aiDescription"].(string); ok && s != "" {
		return types.StringValue(s)
	}
	// Unset at the service. A configured "" already means that, so keep it rather than flip it to
	// null and back on every plan.
	if isKnown(prior) && prior.ValueString() == "" {
		return prior
	}
	return types.StringNull()
}

// resolveFlowLanguageCodes settles language_codes from a flow record's languageCodes.
//
// An absent or empty value keeps the prior: every flow serves at least its main language, so an
// empty list is a response that did not report, not a flow with no languages. The same members in a
// different order keep the prior too, so the configured order survives a service that reorders (its
// ordering is unverified). Anything else is real drift, or an import, and adopts the service's list.
func resolveFlowLanguageCodes(prior types.List, v any) types.List {
	raw, _ := v.([]any)
	got := make([]string, 0, len(raw))
	for _, e := range raw {
		if s, ok := e.(string); ok {
			got = append(got, s)
		}
	}
	if len(got) == 0 {
		if prior.IsUnknown() {
			return types.ListNull(types.StringType)
		}
		return prior
	}
	if isKnown(prior) && sameMembers(listStringValues(prior), got) {
		return prior
	}
	return stringListValue(got)
}

func (r *flowResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m flowModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/flows/"+m.FlowID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "flow "+m.ID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddError("Read flow failed", err.Error())
		return
	}
	// nodes_json is ForceNew and config-authoritative in steady state: don't refresh it from the
	// server on a normal read, because the SDK reshapes nodes and that would cause perpetual diffs.
	//
	// `slot_types` USED TO BE EXEMPTED HERE TOO, and that hid a real failure — see
	// refreshSlotTypes below. It is refreshed on every read now.
	//
	// EXCEPTION — import. On `terraform import` there is no prior state, so leaving
	// these empty makes the first plan want to REPLACE the flow (delete+recreate a
	// live flow!). When they're null/empty we're being read as part of an import, so
	// hydrate them from the API to produce a faithful snapshot.
	if m.NodesJSON.IsNull() || m.NodesJSON.ValueString() == "" {
		if nodes, ok := res.Body["nodes"]; ok && nodes != nil {
			if b, err := json.Marshal(nodes); err == nil {
				m.NodesJSON = types.StringValue(string(b))
			}
		}
		if u, ok := res.Body["untrained"].(bool); ok {
			m.Untrained = types.BoolValue(u)
		}
		if l, ok := res.Body["mainLanguageCode"].(string); ok && l != "" {
			m.MainLanguage = types.StringValue(l)
		}
	}
	// `description` is refreshed on EVERY read, not just on import, because Update can PATCH
	// it: a console-side edit shows up as a diff and the next apply PATCHes it back, so the
	// loop closes. It used to sit inside the import branch above, which meant an out-of-band
	// description edit was invisible forever.
	//
	// `untrained` and `main_language_code` are refreshed here too, for the same reason: both are
	// now in Update's PATCH body, so a console-side change shows up as a diff the next apply can
	// actually settle. While they were create-only this had to stay import-only — refreshing
	// would have opened a diff no apply could close.
	//
	// refreshOptionalString rather than a plain assignment: our write path sends
	// `description: ""` when the config is silent, so the server reports unset as "" and a
	// direct assignment would flip a null state value to "" on the first read and back on
	// every plan after it.
	//
	// `slot_types` is refreshed on EVERY read for the same reason `description` is, and the reason
	// is not hypothetical. It is ForceNew, so a divergence plans as a replacement — which is a plan
	// that can actually settle, unlike `nodes_json`, whose server-side reshaping would churn.
	//
	// While it was import-only, a flow whose slots never reached the service read back clean
	// forever: state claimed the declarations existed, `plan` said "No changes", and the
	// `user_choice` that needed them fell through to escalation on every conversation. Verified
	// live.
	//
	// `ai_description` and `language_codes` are refreshed on every read for the reason `description`
	// is: both are in Update's PATCH body, so a console edit is a diff the next apply settles. There
	// is a second reason, and it is the larger one: ModifyPlan judges a replacement against these
	// values, refusing one that would drop an AI description or a language the configuration does not
	// set, so state has to hold the service's values rather than nothing. Both helpers fill the
	// attributes on import (a null prior) and on the first refresh after upgrading from a version
	// that had neither, so there is no import-only branch and no state upgrade.
	m.refreshSlotTypes(res.Body)
	m.Description = refreshOptionalString(m.Description, res.Body["description"])
	m.AIDescription = refreshAIDescription(m.AIDescription, res.Body)
	m.LanguageCodes = resolveFlowLanguageCodes(m.LanguageCodes, res.Body["languageCodes"])
	m.Metadata = flowMetadataFromWire(m.Metadata, res.Body["metadata"])
	m.ContextVariables = flowContextVariablesFromWire(m.ContextVariables, res.Body["contextVariables"])
	m.MCPJSON = flowMCPFromWire(m.MCPJSON, res.Body["mcp"])
	if u, ok := res.Body["untrained"].(bool); ok {
		m.Untrained = types.BoolValue(u)
	}
	if l, ok := res.Body["mainLanguageCode"].(string); ok && l != "" {
		m.MainLanguage = types.StringValue(l)
	}
	r.applyComputed(&m)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *flowResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// PATCHes the flow's metadata and never `nodes`. Sending nodes is what corrupts the build-time
	// conversation tree, so nodes_json and slot_types force replacement instead. The body is built
	// by flowPatchBody, which sends each field only when it changed.
	//
	// `untrained` and `main_language_code` are in this body because a live probe against the
	// service settled it: `PATCH /sdk/flows/{id}` with only these scalars returned 200, the new
	// values read back, and BOTH nodes survived — the tree was untouched. Before that probe they
	// were sent only on create, so changing either applied clean and altered nothing at the
	// service; for `untrained` that is not cosmetic, since an untrained flow does not capture
	// NLX.Date/NLX.Number slots, so a user setting it false to FIX slot capture was told the fix
	// had landed when it had not.
	//
	// `ai_description` and `language_codes` are in it as well, and the service accepts both on a
	// PATCH. The two language fields travel as a pair: a change to either sends `mainLanguageCode`
	// with `languageCodes`, so a list is never sent without its main. Verified live on 2026-11-02: an
	// in-place `main_language_code` change from en-US to fr-CA on a flow serving en-US and fr-CA
	// sent that pair, and the flow read back with main fr-CA, both languages and its AI
	// description, and re-planned with no changes. A main-language change used to send
	// `languageCodes = [main]`, which reset every other language the flow served; the plan now
	// carries the derived list instead (ModifyPlan, deriveLanguageCodes).
	//
	// An in-place clear of `ai_description` is never sent. A PATCH with "" or null returns success
	// and the value reads back unchanged (verified live on 2026-11-02, one raw PATCH of each), so
	// sending one would report a change that did not happen. ModifyPlan refuses it at plan time, and
	// flowPatchBody refuses it again here for a value that was unknown until apply.
	//
	// STILL UNVERIFIED: whether an application containing a flow whose `untrained` was PATCHed
	// then BUILDS correctly. `untrained` drives the Lex NLU training step, and this repo has seen
	// a flow PATCH break a build before (with nodes in the body). The scalar PATCH persists and
	// preserves the tree; the build after one has not been exercised.
	//
	// What else reaches Update is Computed-attribute churn (`id` resolving to "known after
	// apply"). Erroring unconditionally — as this used to — broke `terraform apply` after an
	// import, where every flow showed exactly that Computed-only diff.
	var m flowModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	var prior flowModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Only call the API if a mutable field actually changed; otherwise this is pure Computed
	// churn and a state write is enough. Each field is sent only when it changed, so an
	// unrelated edit cannot re-assert a value the user did not touch.
	body, err := flowPatchBody(m, prior)
	var pe *flowPatchError
	if errors.As(err, &pe) {
		resp.Diagnostics.AddAttributeError(path.Root(pe.attr), pe.summary, pe.detail)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Update flow failed", err.Error())
		return
	}
	if len(body) > 0 && m.FlowID.ValueString() != "" {
		if _, err := c.Do(ctx, "PATCH", "/sdk/flows/"+m.FlowID.ValueString(), body); err != nil {
			resp.Diagnostics.AddError("Update flow failed", err.Error())
			return
		}
	}
	// Whatever the plan left unknown and this update did not send is still what the flow holds.
	if m.AIDescription.IsUnknown() {
		m.AIDescription = prior.AIDescription
	}
	if m.LanguageCodes.IsUnknown() {
		m.LanguageCodes = prior.LanguageCodes
	}
	if m.Metadata.IsUnknown() {
		m.Metadata = prior.Metadata
	}
	if m.ContextVariables.IsUnknown() {
		m.ContextVariables = prior.ContextVariables
	}
	if m.MCPJSON.IsUnknown() {
		m.MCPJSON = prior.MCPJSON
	}
	r.applyComputed(&m)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// flowPatchError is an update flowPatchBody refuses to send, reported against the attribute it names.
type flowPatchError struct{ attr, summary, detail string }

func (e *flowPatchError) Error() string { return e.summary }

// flowPatchBody builds Update's PATCH from plan and prior state, sending each field only when it
// changed. It is the whole wire contract of an in-place update, kept out of Update so the tests can
// pin it directly.
func flowPatchBody(m, prior flowModel) (map[string]any, error) {
	body := map[string]any{}
	if !m.Description.Equal(prior.Description) {
		body["description"] = m.Description.ValueString()
	}
	if !m.Untrained.Equal(prior.Untrained) && isKnown(m.Untrained) {
		body["untrained"] = m.Untrained.ValueBool()
	}

	// The languages travel as a pair, so a list is never sent without its main and a main change
	// never sends a list that was not planned. Update's comment records the live check of the pair.
	mainChanged := isKnown(m.MainLanguage) && !m.MainLanguage.Equal(prior.MainLanguage)
	listChanged := isKnown(m.LanguageCodes) && !m.LanguageCodes.Equal(prior.LanguageCodes)
	if mainChanged || listChanged {
		if !isKnown(m.LanguageCodes) {
			return nil, &flowPatchError{attr: "language_codes", summary: flowLanguagesSummary,
				detail: fmt.Sprintf("`main_language_code` or `language_codes` changes on flow %q, but the "+
					"planned `language_codes` is not known, so the provider cannot build the list to send "+
					"without risking the flow's other languages, and nothing was sent. Run the plan again "+
					"with refresh enabled, or set `language_codes` in this resource.", m.FlowID.ValueString())}
		}
		lang := flowDefaultMainLanguage
		switch {
		case isKnown(m.MainLanguage) && m.MainLanguage.ValueString() != "":
			lang = m.MainLanguage.ValueString()
		case isKnown(prior.MainLanguage) && prior.MainLanguage.ValueString() != "":
			lang = prior.MainLanguage.ValueString()
		}
		body["mainLanguageCode"] = lang
		body["languageCodes"] = listStrings(m.LanguageCodes)
	}

	if isKnown(m.AIDescription) && !m.AIDescription.Equal(prior.AIDescription) {
		switch v := m.AIDescription.ValueString(); {
		case v == "" && isKnown(prior.AIDescription) && prior.AIDescription.ValueString() != "":
			return nil, &flowPatchError{attr: "ai_description", summary: flowAIClearSummary,
				detail: fmt.Sprintf("`ai_description` resolved to `\"\"` during apply, on flow %q, which has "+
					"an AI description. The ACXD API cannot clear one in place (a `PATCH` with `\"\"` returns "+
					"success and changes nothing), so this update stops instead of reporting a change that "+
					"did not happen, and nothing was sent. `ai_description = \"\"` takes effect only when a "+
					"flow is created.", m.FlowID.ValueString())}
		case v == "":
			// null to "": the flow has no AI description, and "" asks for none. Nothing to send.
		default:
			body["aiDescription"] = v
		}
	}
	// The flow-level fields of flow_fields.go, each when set and changed. A PATCH that leaves them out
	// keeps them, and one that carries them replaces them (both measured live 2026-12-23).
	if isKnown(m.Metadata) && !m.Metadata.Equal(prior.Metadata) {
		body["metadata"] = flowMetadataToWire(m.Metadata)
	}
	if isKnown(m.ContextVariables) && !m.ContextVariables.Equal(prior.ContextVariables) {
		body["contextVariables"] = flowContextVariablesToWire(m.ContextVariables)
	}
	if isKnown(m.MCPJSON) && !m.MCPJSON.Equal(prior.MCPJSON) {
		mcp, err := flowMCPToWire(m.MCPJSON)
		if err != nil {
			return nil, err
		}
		if mcp != nil {
			body["mcp"] = mcp
		}
	}
	return body, nil
}

func (r *flowResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m flowModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	id := m.FlowID.ValueString()
	if err := serializedDelete(ctx, "acxd_flow."+id, func() (*client.Response, error) {
		return c.Do(ctx, "DELETE", "/sdk/flows/"+id, nil)
	}); err != nil {
		resp.Diagnostics.AddError("Delete flow failed", err.Error())
	}
}

func (r *flowResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("flow_id"), req, resp)
}

// applyComputed resolves whatever is still unresolved before state is written. Create and Update
// settle ai_description and language_codes from the plan first, so here they are backstops, and a
// language list is never guessed: a null one is filled by the next refresh.
func (r *flowResource) applyComputed(m *flowModel) {
	m.ID = m.FlowID
	if m.Untrained.IsNull() || m.Untrained.IsUnknown() {
		m.Untrained = types.BoolValue(flowDefaultUntrained)
	}
	if m.MainLanguage.IsNull() || m.MainLanguage.IsUnknown() || m.MainLanguage.ValueString() == "" {
		m.MainLanguage = types.StringValue(flowDefaultMainLanguage)
	}
	if m.AIDescription.IsUnknown() {
		m.AIDescription = types.StringNull()
	}
	if m.LanguageCodes.IsUnknown() {
		m.LanguageCodes = types.ListNull(types.StringType)
	}
	if m.Metadata.IsUnknown() {
		m.Metadata = types.ObjectNull(flowMetadataAttrTypes)
	}
	if m.ContextVariables.IsUnknown() {
		m.ContextVariables = types.ListNull(flowContextVariableType())
	}
	if m.MCPJSON.IsUnknown() {
		m.MCPJSON = types.StringNull()
	}
	for i := range m.SlotTypes {
		if m.SlotTypes[i].Regex.IsUnknown() {
			m.SlotTypes[i].Regex = types.StringNull()
		}
		if m.SlotTypes[i].Examples.IsUnknown() {
			m.SlotTypes[i].Examples = types.ListNull(types.StringType)
		}
		if m.SlotTypes[i].AIDescription.IsUnknown() {
			m.SlotTypes[i].AIDescription = types.StringNull()
		}
		if m.SlotTypes[i].Sensitive.IsNull() || m.SlotTypes[i].Sensitive.IsUnknown() {
			m.SlotTypes[i].Sensitive = types.BoolValue(flowDefaultSensitive)
		}
	}
}
