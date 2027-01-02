// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// contextAttributeResource manages a workspace context attribute — a named slot that
// flows read and write as `{Context.<name>}`. LIVE-VERIFIED (the service: the insurance test application's
// exampleCustomerId / exampleCustomerName / exampleGreeted).
//
// Typed replacement for the generic fields_json passthrough: the
// shape is tiny and fully known, so there was never a reason for it to be a blob.
// `schema_json` stays JSON on purpose — it is a Smithy `Document`, i.e. genuinely open.
//
// Migration is additive: `fields_json` still works (deprecated) because the live application's
// state holds three of these, each with fields_json set. Both forms feed one builder.
type contextAttributeResource struct{ c *client.Client }

// NewContextVariableResource registers the canonical `acxd_context_variable`.
func NewContextVariableResource() resource.Resource { return &contextAttributeResource{} }

type contextAttributeModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Name        types.String `tfsdk:"name"`

	// Typed form.
	Type                         types.String `tfsdk:"type"`
	SchemaJSON                   types.String `tfsdk:"schema_json"`
	DisallowExternalModification types.Bool   `tfsdk:"disallow_external_modification"`

	// Deprecated blob form, kept so existing state keeps working.
	FieldsJSON types.String `tfsdk:"fields_json"`
}

func (r *contextAttributeResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_context_variable"
}

func (r *contextAttributeResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A workspace context variable, referenced from flows as `{Context.<name>}`. " +
			"An application build validates those references, so a missing context variable makes the application " +
			"structurally invalid.\n\nNamed *context attributes* before the service renamed the collection; " +
			"`acxd_context_attribute` was the provider's earlier name for it.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `name`; the SDK keys context variables by name.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Variable name, e.g. `exampleCustomerId`. Changing it replaces the variable.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"type": schema.StringAttribute{
				Optional: true,
				Computed: true,
				// Live the service returns "text" even when the create body said "string", so
				// this is Computed as well as Optional: the server is authoritative.
				MarkdownDescription: "Variable type as the service reports it (e.g. `text`). Server-assigned when omitted.",
			},
			"schema_json": schema.StringAttribute{
				Optional: true,
				// Computed because the service fills in `{"type":"string"}` when none is sent, and cannot
				// remove one. Without it, every variable that set no schema planned its removal forever.
				Computed: true,
				// Smithy models this as `Document` — an open JSON value — so it stays a
				// JSON string by design.
				// NOT Sensitive: this declares the SHAPE of a value ("type": "string"), never
				// a value, so keeping it visible makes diffs readable at no security cost.
				MarkdownDescription: "JSON Schema for the value, e.g. `jsonencode({ type = \"string\" })`. Free-form: the SDK models this as an open document. The service assigns `{\"type\":\"string\"}` to a new variable that omits it; on an existing one, omitting it keeps the current schema.",
				PlanModifiers:       []planmodifier.String{jsonSemanticEquality{}, stringplanmodifier.UseStateForUnknown()},
			},
			"disallow_external_modification": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				MarkdownDescription: "When true, only the application may modify the value (not an external caller). Omit it to leave the current setting alone; set `false` to turn it off.",
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"fields_json": schema.StringAttribute{
				Optional:           true,
				DeprecationMessage: "Use the typed `type`, `schema_json` and `disallow_external_modification` attributes instead. `fields_json` still works and will be removed in the next major version.",
				// Sensitive because it is a FREE-FORM passthrough: whatever the user puts in
				// it is merged verbatim into the request body, so the provider cannot know
				// whether it holds secret material. The rule this provider follows: an
				// untyped blob is Sensitive (we can't inspect it); typed fields are marked
				// individually (see webhook `headers[].value`). Guarded by
				// TestProvider_SensitiveAttributes — the leak was exactly this.
				Sensitive:           true,
				MarkdownDescription: "**Deprecated** — use the typed attributes. Remaining fields as a raw JSON object, merged into the request body. Marked sensitive: a free-form blob may carry anything.",
				PlanModifiers:       []planmodifier.String{jsonSemanticEquality{}},
			},
		},
	}
}

func (r *contextAttributeResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// contextAttributeFrontDoorError: unlike settings/webhook, "neither" is legal here —
// a context attribute needs nothing but a name. Only "both" is a conflict.
func contextAttributeFrontDoorError(typedSet, jsonSet bool) error {
	if typedSet && jsonSet {
		return fmt.Errorf("`fields_json` conflicts with the typed `type`/`schema_json`/`disallow_external_modification` attributes: set one form, not both (prefer the typed attributes)")
	}
	return nil
}

func (r *contextAttributeResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m contextAttributeModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// Judged only when every attribute it reads is known (see anyUnknown).
	if anyUnknown(m.SchemaJSON, m.DisallowExternalModification, m.FieldsJSON) {
		return
	}
	if err := contextAttributeFrontDoorError(m.typedSet(), m.jsonSet()); err != nil {
		resp.Diagnostics.AddError("Conflicting context attribute configuration", err.Error())
	}
}

func (m *contextAttributeModel) jsonSet() bool {
	return !m.FieldsJSON.IsNull() && !m.FieldsJSON.IsUnknown() && m.FieldsJSON.ValueString() != ""
}

// typedSet deliberately ignores `type`: it is Optional+Computed, so after the first apply
// it is populated from the server on EVERY plan. Counting it would make a config that only
// sets fields_json look like it sets both forms, and the resource would stop working.
func (m *contextAttributeModel) typedSet() bool {
	return (!m.SchemaJSON.IsNull() && m.SchemaJSON.ValueString() != "") ||
		!m.DisallowExternalModification.IsNull()
}

// body builds the request from whichever front door is in use. Both must produce the same
// shape — contextAttributeTypedAndJSONAgree in the tests pins that.
func (m *contextAttributeModel) body() (map[string]any, error) {
	out := map[string]any{"name": m.Name.ValueString()}
	if m.jsonSet() {
		var extra map[string]any
		if err := json.Unmarshal([]byte(m.FieldsJSON.ValueString()), &extra); err != nil {
			return nil, fmt.Errorf("fields_json is not a valid JSON object: %w", err)
		}
		for k, v := range extra {
			out[k] = v
		}
		return out, nil
	}
	if !m.Type.IsNull() && !m.Type.IsUnknown() && m.Type.ValueString() != "" {
		out["type"] = m.Type.ValueString()
	}
	if !m.SchemaJSON.IsNull() && m.SchemaJSON.ValueString() != "" {
		var sc any
		if err := json.Unmarshal([]byte(m.SchemaJSON.ValueString()), &sc); err != nil {
			return nil, fmt.Errorf("schema_json is not valid JSON: %w", err)
		}
		out["schema"] = sc
	}
	putBoolIfSet(out, "disallowExternalModification", m.DisallowExternalModification)
	return out, nil
}

// settleComputed resolves what the plan left unknown from a write's response, or null: the framework
// rejects an unknown value after apply. With `fields_json` in charge the schema stays null, since that
// blob is sensitive and `schema_json` is not.
func (m *contextAttributeModel) settleComputed(b map[string]any) {
	if m.Type.IsNull() || m.Type.IsUnknown() {
		m.Type = types.StringValue("text") // what the service reports for a plain value
		if v, ok := b["type"].(string); ok && v != "" {
			m.Type = types.StringValue(v)
		}
	}
	if m.SchemaJSON.IsUnknown() {
		m.SchemaJSON = types.StringNull()
		if !m.jsonSet() {
			m.SchemaJSON = sdkJSONString(b["schema"])
		}
	}
	if m.DisallowExternalModification.IsUnknown() {
		m.DisallowExternalModification = types.BoolNull()
		if v, ok := b["disallowExternalModification"].(bool); ok {
			m.DisallowExternalModification = types.BoolValue(v)
		}
	}
}

// contextVariableMu makes this process send one context-variable write at a time.
//
// The service loses writes that overlap and reports them as done. Measured in a sandbox workspace
// with ten requests at a time: 10 of 40 creates answered 201 and 18 of 40 updates answered 200, and
// reading the list afterwards showed none of those 28 had been stored. The apply succeeded and the
// next plan created the variables again. There is no error to retry, unlike the "modified
// concurrently" 409 the other types answer with, so the overlap itself has to go. Sent one at a
// time, 24 of 24 creates were stored while other types were being written in parallel.
//
// It covers one process. Two applies against one workspace, or two provider configurations for it
// in one apply, can still overlap.
var contextVariableMu sync.Mutex

func writeContextVariable(ctx context.Context, c *client.Client, method, path string, body any) (*client.Response, error) {
	contextVariableMu.Lock()
	defer contextVariableMu.Unlock()
	return c.Do(ctx, method, path, body)
}

func (r *contextAttributeResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m contextAttributeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid context_attribute", err.Error())
		return
	}
	res, err := writeContextVariable(ctx, c, "POST", "/sdk/context-variables", body)
	if err != nil {
		resp.Diagnostics.AddError("Create context_attribute failed", err.Error())
		return
	}
	m.ID = m.Name
	m.settleComputed(res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *contextAttributeResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m contextAttributeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/context-variables/"+m.Name.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		// The whole context-attributes domain has returned 403 on every route at times
		//. A failed check
		// says NOTHING about existence, so fall back to LIST and, when that is also
		// unavailable, KEEP STATE — never infer deletion from an outage, or the next plan
		// tries to re-create three live attributes whose writes are also 403.
		//
		// One 403 must NOT be swept into that fallback: a rejected credential. It says
		// nothing about this domain's routing, and degrading it to a warning leaves a plan
		// reporting "No changes" for an attribute nothing was read from.
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "context_attribute "+m.Name.ValueString(), err)
			return
		}
		if res != nil && (res.Status == 400 || res.Status == 403 || res.Status == 405) {
			lr := listFindErr(ctx, c, "/sdk/context-variables", "name", m.Name.ValueString())
			switch lr.found {
			case existsYes:
				// GetContextVariable by name does not exist (403 unmatched-route, still true
				// after the rename), so the LIST item IS the authoritative read. Hydrating
				// here is not optional: without it `terraform import` returns a resource
				// carrying only its name.
				m.hydrate(lr.item)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			case existsNo:
				resp.State.RemoveResource(ctx)
			case existsUnknown:
				if lr.authDenied() {
					authDenialError(&resp.Diagnostics, "context_attribute "+m.Name.ValueString(), lr.err)
					return
				}
				degradedReadWarning(&resp.Diagnostics, "context_attribute "+m.Name.ValueString(), err, lr)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			}
			return
		}
		resp.Diagnostics.AddError("Read context_attribute failed", err.Error())
		return
	}
	m.hydrate(res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// hydrate copies the server state onto the model. Shared by the normal read and the LIST
// fallback so the two cannot drift — the fallback previously set state without hydrating,
// which made `terraform import` return a resource with nothing but its name.
func (m *contextAttributeModel) hydrate(b map[string]any) {
	if b == nil {
		return
	}
	m.ID = m.Name
	m.Type = refreshOptionalString(m.Type, b["type"])
	switch {
	case m.jsonSet():
		m.FieldsJSON = refreshDeclaredJSON(m.FieldsJSON, b, "name")
	case !m.SchemaJSON.IsNull() && m.SchemaJSON.ValueString() != "":
		// Steady state: only the keys the config declares, so the server's added defaults
		// do not manufacture a permanent diff.
		m.SchemaJSON = refreshDeclaredJSON(m.SchemaJSON, b["schema"])
	default:
		// EXCEPTION — import: neither JSON form is in state, so take the server's schema
		// verbatim for a faithful snapshot. Guarded on presence so a variable without a
		// schema keeps a null schema_json rather than gaining a literal "null".
		if sch, ok := b["schema"]; ok && sch != nil {
			if enc, err := json.Marshal(sch); err == nil {
				m.SchemaJSON = types.StringValue(string(enc))
			}
		}
	}
	// The service leaves the flag out until something sets it, so an unset one stays null.
	if v, ok := b["disallowExternalModification"].(bool); ok && (v || !m.DisallowExternalModification.IsNull()) {
		m.DisallowExternalModification = types.BoolValue(v)
	}
}

// ModifyPlan refuses the one change the service cannot make: `schema_json = ""` on a variable that has a
// schema, which body() leaves out.
func (r *contextAttributeResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	refuseIgnoredClear(ctx, req, &resp.Diagnostics, "schema_json", "context variable",
		"The service's own default is `jsonencode({ type = \"string\" })`.", "name", "workspace_id")
}

func (r *contextAttributeResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m contextAttributeModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	// Send only what the configuration sets: the plan carries the state's value for an omitted one.
	var cfg contextAttributeModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	send := m
	send.SchemaJSON, send.DisallowExternalModification = cfg.SchemaJSON, cfg.DisallowExternalModification
	body, err := send.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid context_attribute", err.Error())
		return
	}
	delete(body, "name") // the identifier lives in the path, not the PATCH body
	res, err := writeContextVariable(ctx, c, "PATCH", "/sdk/context-variables/"+m.Name.ValueString(), body)
	if err != nil {
		resp.Diagnostics.AddError("Update context_attribute failed", err.Error())
		return
	}
	m.ID = m.Name
	m.settleComputed(res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *contextAttributeResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m contextAttributeModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	// CHECKED BEFORE THE DELETE, so the warning names a live reference rather than a dangling one, and
	// so it appears in the apply that causes the problem rather than in the next plan. See the reasoning
	// on warnIfContextVariableStillReferenced: a warning, never an error, because Terraform does not
	// order this against a flow update that would make it moot.
	warnIfContextVariableStillReferenced(ctx, c, m.Name.ValueString(), &resp.Diagnostics)
	if res, err := writeContextVariable(ctx, c, "DELETE", "/sdk/context-variables/"+m.Name.ValueString(), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete context_attribute failed", err.Error())
		}
	}
}

func (r *contextAttributeResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("name"), req, resp)
}
