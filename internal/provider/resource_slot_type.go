// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// slotTypeResource manages a custom slot type. VERIFIED LIVE (the service; 6 created).
//
// Encoded gotcha:
// recreating a slot type makes the backend assign fresh valueIds, which breaks
// `slot_value_id` conditions in ported user_choice nodes (they reference the
// original valueId as a constant_id → the picker loops forever). The SDK honors
// an explicit `valueId` on write, so `values` here accepts an optional pinned
// value_id per entry — declare them once and they survive recreate.
type slotTypeResource struct{ c *client.Client }

func NewSlotTypeResource() resource.Resource { return &slotTypeResource{} }

type slotValueModel struct {
	Value    types.String   `tfsdk:"value"`
	ValueID  types.String   `tfsdk:"value_id"`
	Synonyms []types.String `tfsdk:"synonyms"`
	// The three below are Optional+Computed and keyed on `value`: omitted, each keeps what the service
	// holds for the value of the same name. The service replaces `values` wholesale on update, so an
	// update that left them out used to erase them (measured live 2026-12-22).
	SkipTraining    types.Bool   `tfsdk:"skip_training"`
	SkipTranslation types.Bool   `tfsdk:"skip_translation"`
	ChoicePayload   types.String `tfsdk:"choice_payload"`
}

// slotValueInputFields is SlotTypeValue in the public SDK model: what a write accepts for one value.
// A parity test against the public SDK model pins it.
var slotValueInputFields = []string{"value", "valueId", "synonyms", "skipTraining", "skipTranslation", "translated", "choicePayload"}

type slotTypeModelRes struct {
	ID          types.String     `tfsdk:"id"`
	WorkspaceID types.String     `tfsdk:"workspace_id"`
	SlotTypeID  types.String     `tfsdk:"slot_type_id"`
	Description types.String     `tfsdk:"description"`
	Sensitive   types.Bool       `tfsdk:"sensitive"`
	Values      []slotValueModel `tfsdk:"values"`
	// MainLanguageCode is the language the values are written in. The service fails every translation
	// write for a slot type stored without one (500 "Failed to update translations.", measured
	// 2026-12-18 and confirmed fixed by setting it, 2026-12-20), so it defaults to en-US on create.
	MainLanguageCode types.String `tfsdk:"main_language_code"`
}

func (r *slotTypeResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_slot_type"
}

func (r *slotTypeResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A custom slot type. Pin `value_id` per value so flow `slot_value_id` routing survives recreate.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id":           schema.StringAttribute{Computed: true, MarkdownDescription: "Same as `slot_type_id`; the SDK keys slot types by the caller-supplied id, so there is no separate server id to reference.", PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"slot_type_id": schema.StringAttribute{Required: true, MarkdownDescription: "Alpha-only id, 3-100 chars."},
			"description":  schema.StringAttribute{Optional: true, MarkdownDescription: "Human description, max 200 characters. Refreshed on read, so a console edit shows up in `terraform plan`."},
			// No framework Default. A default is re-applied on every plan where the config is
			// silent, overriding the prior state value — so an imported slot type carrying
			// `sensitive = true` would plan false and Update would PATCH the redaction OFF.
			// Create/Update resolve the value instead, which leaves the server authoritative.
			//
			// UseNonNullStateForUnknown is what keeps it authoritative on update. Without it, any
			// other change to the resource plans an omitted `sensitive` as unknown, body() sent that
			// as false, and an unrelated edit switched off redaction the console or an import had set.
			// Not UseStateForUnknown: that one also copies a NULL state value into the plan, which is
			// what import leaves when the service's response omits `sensitive`, and Update's
			// resolution to false would then fail the apply as an inconsistent result.
			"sensitive": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseNonNullStateForUnknown()},
				MarkdownDescription: "Whether values captured into this slot are redacted in transcripts and logs. Omitted on create, it is `false`. On an existing slot type, omitting it keeps the current value, including one set in the console. A change to `workspace_id` replaces the slot type, and the plan refuses that while the slot type is sensitive and this attribute is omitted. A replacement Terraform forces by itself, through `-replace`, `replace_triggered_by` or a taint, creates the slot type from configuration alone, so set `true` explicitly wherever redaction matters, and `false` to turn it off. The server's value is adopted on read.",
			},
			"main_language_code": schema.StringAttribute{
				Optional:      true,
				Computed:      true,
				Validators:    []validator.String{stringOneOf(sdkLanguageCodes...)},
				PlanModifiers: []planmodifier.String{defaultOnCreate("en-US"), stringplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "The language `values` are written in. Defaults to `en-US` on create, shown in the plan. On an " +
					"existing slot type, omitting it keeps the current value, including none. Changed in place.\n\n" +
					"A slot type needs one to be translated: the service fails every translation write for a slot type " +
					"stored without a main language, with `500 Failed to update translations.` Slot types created through " +
					"the API without one, including by this provider before 1.5.0, have none. Set it on those before " +
					"translating them.",
			},
			"values": schema.ListNestedAttribute{
				Required:            true,
				MarkdownDescription: "Enumerated values. Pin `value_id` to keep flow routing stable across recreate. Refreshed on read, so values added or removed in the console show up in `terraform plan`.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"value":    schema.StringAttribute{Required: true, MarkdownDescription: "The canonical value. It is also the identity a refresh matches on — not list position — so reordering `values` does not churn the plan."},
						"value_id": schema.StringAttribute{Optional: true, MarkdownDescription: "Explicit valueId (honored by the SDK); pin to survive recreate."},
						"synonyms": schema.ListAttribute{
							Optional:            true,
							ElementType:         types.StringType,
							MarkdownDescription: "Alternative phrasings that resolve to `value`. Omitting the list and declaring `[]` are equivalent, and a refresh keeps whichever form the config used.",
						},
						"skip_training": schema.BoolAttribute{
							Optional:            true,
							Computed:            true,
							PlanModifiers:       []planmodifier.Bool{keepBoolByKey{key: "value"}},
							MarkdownDescription: "Leave this value out of NLU training. " + slotValueKeepNote,
						},
						"skip_translation": schema.BoolAttribute{
							Optional:            true,
							Computed:            true,
							PlanModifiers:       []planmodifier.Bool{keepBoolByKey{key: "value"}},
							MarkdownDescription: "Leave this value out of translation. " + slotValueKeepNote,
						},
						"choice_payload": schema.StringAttribute{
							Optional:            true,
							Computed:            true,
							Validators:          []validator.String{stringMaxLen(200)},
							PlanModifiers:       []planmodifier.String{keepStringByKey{key: "value"}},
							MarkdownDescription: "Payload returned when a customer picks this value from a choice list, max 200 characters. `\"\"` sends an empty payload. " + slotValueKeepNote,
						},
					},
				},
			},
		},
	}
}

func (r *slotTypeResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// slotValueKeepNote is the shared omit-keeps sentence for a value's optional fields.
const slotValueKeepNote = "Omitted, it keeps the current value of the entry with the same `value`, including one set in the " +
	"console, and a refresh adopts the service's value. Removing it from the configuration stops managing it; " +
	"set it explicitly to change it."

func (m *slotTypeModelRes) body() map[string]any {
	vals := make([]any, 0, len(m.Values))
	for _, v := range m.Values {
		entry := map[string]any{"value": v.Value.ValueString()}
		if !v.ValueID.IsNull() && v.ValueID.ValueString() != "" {
			entry["valueId"] = v.ValueID.ValueString()
		}
		syns := make([]any, 0, len(v.Synonyms))
		for _, s := range v.Synonyms {
			syns = append(syns, s.ValueString())
		}
		entry["synonyms"] = syns
		putBoolIfSet(entry, "skipTraining", v.SkipTraining)
		putBoolIfSet(entry, "skipTranslation", v.SkipTranslation)
		if s, ok := knownString(v.ChoicePayload); ok {
			entry["choicePayload"] = s
		}
		vals = append(vals, entry)
	}
	out := map[string]any{"slotTypeId": m.SlotTypeID.ValueString(), "values": vals}
	// Never send an unknown as a value. The service stores a missing `sensitive` as false on create,
	// and stored it as false on update too until a service fix (measured live 2026-12-02; kept on
	// update in ca-central-1 by 2026-12-08). So the plan modifier above, which puts the state value
	// into the plan, is what keeps redaction on, against either version of the service.
	if !m.Sensitive.IsNull() && !m.Sensitive.IsUnknown() {
		out["sensitive"] = m.Sensitive.ValueBool()
	}
	if m.Description.ValueString() != "" {
		out["description"] = m.Description.ValueString()
	}
	if s, ok := knownString(m.MainLanguageCode); ok {
		out["mainLanguageCode"] = s
	}
	return out
}

func (r *slotTypeResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m slotTypeModelRes
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	// Slot-type creates fail under concurrent creates the same way flows do, so they share one mutex
	// with them — the failure is NOT per-collection. Found by applying a 9-resource application without
	// `-parallelism=1` after serializing only flows: it then failed on `slots items` instead.
	// A failed slot-type create leaves nothing behind (after every concurrent-modification 409 the id
	// read 404), so it needs none of the check-and-cleanup acxd_flow does (createFlowOnce).
	// createFailed hands serializedCreate the status; any other 409 is never retried. The client's own
	// retry is off here, because serializedCreate does that with longer waits.
	if err := serializedCreate(ctx, "acxd_slot_type."+m.SlotTypeID.ValueString(),
		func() error {
			res, e := c.DoOnce(ctx, "POST", "/sdk/slot-types", m.body())
			return createFailed(res, e)
		}); err != nil {
		resp.Diagnostics.AddError("Create slot_type failed", err.Error())
		return
	}
	m.ID = m.SlotTypeID
	if m.Sensitive.IsNull() || m.Sensitive.IsUnknown() {
		m.Sensitive = types.BoolValue(false)
	}
	if m.MainLanguageCode.IsUnknown() {
		m.MainLanguageCode = types.StringNull()
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *slotTypeResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m slotTypeModelRes
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/slot-types/"+m.SlotTypeID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "slot_type "+m.SlotTypeID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddError("Read slot_type failed", err.Error())
		return
	}
	m.ID = m.SlotTypeID
	r.hydrate(&m, res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// hydrate refreshes the managed attributes from a GetSlotType response so a value added,
// removed, or re-synonymed in the ACXD console becomes a visible diff. Read used to write
// back exactly the state it was handed, which made every slot-type edit invisible to
// `terraform plan`.
//
// The care here is all about not manufacturing diffs on an UNCHANGED slot type. Three
// state-vs-wire mismatches would each cause perpetual churn if hydrated naively:
// - value ORDER: the server may list values in its own order, and `values` is a
// positional list, so mirroring its order would diff against the config order.
// Existing values therefore keep their prior positions; server-only values are
// appended.
// - value_id: unpinned entries are null in state (see the header note — the backend
// mints fresh valueIds on recreate). Adopting the server's uuid would make every
// unpinned value a permanent `null -> "<uuid>"` diff AND silently change what the
// next apply sends. Only pinned entries are refreshed.
// - synonyms null-vs-[]: our writes always send `synonyms: []` and the server echoes
// `[]`, but a config that omits `synonyms` has it NULL in state. So when the synonym
// sets match, the PRIOR representation is kept verbatim.
func (r *slotTypeResource) hydrate(m *slotTypeModelRes, body map[string]any) {
	values, ok := body["values"].([]any)
	if !ok {
		// `values` is @required on the SlotType shape, so an absent key means a malformed or
		// summary response — not an empty slot type. Blanking a Required list here would plan
		// a destructive rewrite of a live slot type.
		return
	}
	// Index the wire values by `value`, which is the identity users author against.
	wire := make(map[string]map[string]any, len(values))
	order := make([]string, 0, len(values))
	for _, it := range values {
		vm, ok := it.(map[string]any)
		if !ok {
			continue
		}
		val, _ := vm["value"].(string)
		if val == "" {
			continue
		}
		if _, dup := wire[val]; !dup {
			order = append(order, val)
		}
		wire[val] = vm
	}
	refreshed := make([]slotValueModel, 0, len(wire))
	seen := make(map[string]bool, len(wire))
	// Prior entries first, in their existing order, dropping any the server no longer has.
	for _, prior := range m.Values {
		val := prior.Value.ValueString()
		vm, still := wire[val]
		if !still || seen[val] {
			continue
		}
		seen[val] = true
		refreshed = append(refreshed, mergeSlotValue(prior, vm))
	}
	// Then values that appeared server-side.
	for _, val := range order {
		if seen[val] {
			continue
		}
		seen[val] = true
		refreshed = append(refreshed, mergeSlotValue(slotValueModel{}, wire[val]))
	}
	m.Values = refreshed
	// `sensitive` is Optional+Computed and Create/Update resolve it to a concrete bool, so
	// the server's value is authoritative and safe to adopt.
	if s, ok := body["sensitive"].(bool); ok {
		m.Sensitive = types.BoolValue(s)
	}
	m.Description = refreshOptionalString(m.Description, body["description"])
	// Computed, so the service's value is the truth, including none: a slot type stored without a main
	// language shows null rather than a value the configuration assumed.
	if s, ok := body["mainLanguageCode"].(string); ok && s != "" {
		m.MainLanguageCode = types.StringValue(s)
	} else {
		m.MainLanguageCode = types.StringNull()
	}
}

// mergeSlotValue folds one wire value into its prior state entry (zero value when the
// entry is new server-side).
func mergeSlotValue(prior slotValueModel, vm map[string]any) slotValueModel {
	val, _ := vm["value"].(string)
	out := slotValueModel{
		Value:           types.StringValue(val),
		ValueID:         types.StringNull(),
		Synonyms:        prior.Synonyms,
		SkipTraining:    refreshKeyedBool(prior.SkipTraining, vm["skipTraining"]),
		SkipTranslation: refreshKeyedBool(prior.SkipTranslation, vm["skipTranslation"]),
		ChoicePayload:   refreshKeyedString(prior.ChoicePayload, vm["choicePayload"]),
	}
	// Only a pinned value_id is refreshed; see hydrate's note.
	if !prior.ValueID.IsNull() && prior.ValueID.ValueString() != "" {
		out.ValueID = prior.ValueID
		if vid, _ := vm["valueId"].(string); vid != "" {
			out.ValueID = types.StringValue(vid)
		}
	}
	syns := make([]types.String, 0, 4)
	if raw, ok := vm["synonyms"].([]any); ok {
		for _, s := range raw {
			if str, ok := s.(string); ok {
				syns = append(syns, types.StringValue(str))
			}
		}
	}
	if slotSynonymsEqual(prior.Synonyms, syns) {
		return out // unchanged → keep the prior null-vs-[] representation
	}
	out.Synonyms = syns
	return out
}

// refreshKeyedBool adopts the service's value for an Optional+Computed bool. An absent key reads as
// unset, except that a prior false is kept: false and unset mean the same thing to the service, and
// flipping between them would be a diff no apply settles.
func refreshKeyedBool(prior types.Bool, v any) types.Bool {
	if b, ok := v.(bool); ok {
		return types.BoolValue(b)
	}
	if isKnown(prior) && !prior.ValueBool() {
		return prior
	}
	return types.BoolNull()
}

// refreshKeyedString is refreshKeyedBool for a string, where "" plays the part of false.
func refreshKeyedString(prior types.String, v any) types.String {
	if s, ok := v.(string); ok && s != "" {
		return types.StringValue(s)
	}
	if isKnown(prior) && prior.ValueString() == "" {
		return prior
	}
	return types.StringNull()
}

// slotSynonymsEqual compares synonym lists order-sensitively, treating null and [] as
// equal — both mean "no synonyms", and flip-flopping between them is pure churn.
func slotSynonymsEqual(a, b []types.String) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}

func (r *slotTypeResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m slotTypeModelRes
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var prior slotTypeModelRes
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body := m.body()
	clearRemovedString(body, "description", m.Description, prior.Description)
	// The service replaces `values` wholesale, so read what it holds first and carry over the fields
	// of each value this provider does not model. Without this, an update erased them (measured live
	// 2026-12-22: choicePayload, skipTraining and skipTranslation all gone after adding a synonym). A
	// failed read fails the update rather than risk that.
	cur, err := c.Do(ctx, "GET", "/sdk/slot-types/"+m.SlotTypeID.ValueString(), nil)
	if err != nil {
		resp.Diagnostics.AddError("Update slot_type failed",
			"Could not read the slot type before updating it, and an update without that read would erase "+
				"value fields this provider does not manage. "+err.Error())
		return
	}
	if held, ok := cur.Body["values"].([]any); ok {
		out, _ := body["values"].([]any)
		keepUnmodeledKeys(out, held, "value", slotValueInputFields)
	}
	if _, err := c.Do(ctx, "PATCH", "/sdk/slot-types/"+m.SlotTypeID.ValueString(), body); err != nil {
		resp.Diagnostics.AddError("Update slot_type failed", err.Error())
		return
	}
	m.ID = m.SlotTypeID
	// `sensitive` is Optional+Computed. With the config silent, the plan carries the prior state
	// value, or unknown when there is none (null state, as an import can leave), and the framework
	// rejects an unknown value after apply ("Provider returned invalid result object after apply").
	// Resolve an unknown or null to a concrete value. Same class of bug as the language_codes
	// Computed-list issue.
	if m.Sensitive.IsUnknown() || m.Sensitive.IsNull() {
		m.Sensitive = types.BoolValue(false)
	}
	if m.MainLanguageCode.IsUnknown() {
		m.MainLanguageCode = types.StringNull()
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *slotTypeResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m slotTypeModelRes
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	id := m.SlotTypeID.ValueString()
	if err := serializedDelete(ctx, "acxd_slot_type."+id, func() (*client.Response, error) {
		return c.Do(ctx, "DELETE", "/sdk/slot-types/"+id, nil)
	}); err != nil {
		resp.Diagnostics.AddError("Delete slot_type failed", err.Error())
	}
}

func (r *slotTypeResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("slot_type_id"), req, resp)
}
