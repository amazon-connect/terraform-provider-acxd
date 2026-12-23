// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"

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

// modalityResource manages a modality — the payload schema for a structured (non-text)
// response a flow can send, e.g. a card or form rendered by the client.
//
// Hand-modeled from the Smithy model (modalities.smithy) rather than from observed traffic. CRUD is
// exercised live: TestAccTypedModality creates, imports and re-plans
// one against the service. The example-insurance application is text-only, so nothing renders a modality
// at conversation time — the resource lifecycle is verified, the runtime behavior is not.
//
// Typed except for one field, deliberately: ModalitySchema.properties is a map of
// ModalitySchema, i.e. RECURSIVE. Terraform's type system cannot express a recursive
// nested attribute (a schema is a finite tree), so `properties_json` stays JSON. That is
// the same "document, not contract" call as flow nodes_json.
type modalityResource struct{ c *client.Client }

func NewModalityResource() resource.Resource { return &modalityResource{} }

// modalitySchemaTypes is the ModalitySchemaType enum.
var modalitySchemaTypes = []string{"string", "number", "boolean", "array", "object"}

type modalityModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ModalityID  types.String `tfsdk:"modality_id"`
	Type        types.String `tfsdk:"type"`
	Description types.String `tfsdk:"description"`
	IsSensitive types.Bool   `tfsdk:"is_sensitive"`

	// Recursive sub-schema — see the type comment.
	PropertiesJSON types.String `tfsdk:"properties_json"`
	// ItemsJSON is schema.items, the element schema of an array modality. The service requires it for
	// type = "array" on create and on every update (400 "schema.items is required.", measured live
	// 2026-12-22), so before 1.6.0 an array modality could not be updated at all.
	ItemsJSON types.String `tfsdk:"items_json"`
}

func (r *modalityResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_modality"
}

func (r *modalityResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A modality — the payload schema for a structured response (card, form, …).",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `modality_id`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"modality_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Stable id referenced from flow multimodal/generative nodes. Changing it replaces the modality.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"type": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Top-level payload type: `string`, `number`, `boolean`, `array` or `object`.",
				Validators:          []validator.String{stringOneOf(modalitySchemaTypes...)},
			},
			"description": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Human description, max 255 characters.",
				Validators:          []validator.String{stringMaxLen(255)},
			},
			// Optional and Computed, so a read adopts the service's value and a console change shows
			// in the plan. It was Optional only, and a read ignored the service's value while the
			// configuration was silent, so a modality marked sensitive in the console was invisible,
			// and the next update, whose PATCH replaces the whole `schema` object, stored false
			// (measured live 2026-12-02). UseNonNullStateForUnknown keeps the adopted value in the
			// plan so the update sends it, for the same reason as acxd_slot_type's `sensitive`.
			"is_sensitive": schema.BoolAttribute{
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseNonNullStateForUnknown()},
				MarkdownDescription: "Marks the payload sensitive service-side (affects ACXD's own logging/redaction). " +
					"Omitted on create, it is `false`. On an existing modality, omitting it keeps the current value, " +
					"including one set in the console, and the service's value is adopted on read. A change to " +
					"`modality_id` or `workspace_id` replaces the modality, and the plan refuses that while the " +
					"modality is sensitive and this attribute is omitted. A replacement Terraform forces by itself, " +
					"through `-replace`, `replace_triggered_by` or a taint, creates the modality from configuration " +
					"alone, so set `true` explicitly wherever it matters, and `false` to turn it off.",
			},
			"properties_json": schema.StringAttribute{
				Optional: true,
				// Required by the service when type = "object". Left as JSON because the
				// shape is recursive (properties: map[string]ModalitySchema) and Terraform
				// cannot express a recursive nested attribute.
				MarkdownDescription: "Nested properties as JSON, e.g. `jsonencode({ title = { type = \"string\" } })`. " +
					"Required when `type = \"object\"`. JSON because the underlying shape is recursive — " +
					"Terraform's type system cannot express that.",
				PlanModifiers: []planmodifier.String{jsonSemanticEquality{}},
			},
			"items_json": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "The schema of each element, as JSON, e.g. `jsonencode({ type = \"string\" })`. " +
					"Required when `type = \"array\"`: the service refuses to create or update an array modality " +
					"without it. JSON for the same reason as `properties_json`.",
				PlanModifiers: []planmodifier.String{jsonSemanticEquality{}},
			},
		},
	}
}

func (r *modalityResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// ValidateConfig catches the one cross-field rule the model implies: an object payload
// without properties is meaningless, and the service rejects it mid-apply.
func (r *modalityResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m modalityModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if m.Type.ValueString() == "object" && (m.PropertiesJSON.IsNull() || m.PropertiesJSON.ValueString() == "") {
		resp.Diagnostics.AddAttributeError(path.Root("properties_json"),
			"properties_json is required for an object modality",
			`type = "object" describes a structured payload, so it needs at least one property.`)
	}
	if m.Type.ValueString() == "array" && !m.ItemsJSON.IsUnknown() && (m.ItemsJSON.IsNull() || m.ItemsJSON.ValueString() == "") {
		resp.Diagnostics.AddAttributeError(path.Root("items_json"),
			"items_json is required for an array modality",
			`type = "array" needs the schema of its elements, for example items_json = jsonencode({ type = "string" }). `+
				`The service refuses to create or update an array modality without it.`)
	}
}

func (m *modalityModel) body() (map[string]any, error) {
	sch := map[string]any{"type": m.Type.ValueString()}
	if m.Description.ValueString() != "" {
		sch["description"] = m.Description.ValueString()
	}
	if !m.IsSensitive.IsNull() && !m.IsSensitive.IsUnknown() {
		sch["isSensitive"] = m.IsSensitive.ValueBool()
	}
	if !m.PropertiesJSON.IsNull() && m.PropertiesJSON.ValueString() != "" {
		var props any
		if err := json.Unmarshal([]byte(m.PropertiesJSON.ValueString()), &props); err != nil {
			return nil, fmt.Errorf("properties_json is not valid JSON: %w", err)
		}
		sch["properties"] = props
	}
	if !m.ItemsJSON.IsNull() && m.ItemsJSON.ValueString() != "" {
		var items any
		if err := json.Unmarshal([]byte(m.ItemsJSON.ValueString()), &items); err != nil {
			return nil, fmt.Errorf("items_json is not valid JSON: %w", err)
		}
		sch["items"] = items
	}
	return map[string]any{
		"modalityId": m.ModalityID.ValueString(),
		"schema":     sch,
	}, nil
}

func (r *modalityResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m modalityModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid modality", err.Error())
		return
	}
	if _, err := c.Do(ctx, "POST", "/sdk/modalities", body); err != nil {
		resp.Diagnostics.AddError("Create modality failed", err.Error())
		return
	}
	m.resolveIsSensitive()
	m.ID = m.ModalityID
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *modalityResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m modalityModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/modalities/"+m.ModalityID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		// A rejected credential is not drift: fail rather than degrade into the fallback,
		// which would preserve state and report a clean plan on an unread workspace.
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "modality "+m.ModalityID.ValueString(), err)
			return
		}
		if res != nil && (res.Status == 400 || res.Status == 403 || res.Status == 405) {
			lr := listFindErr(ctx, c, "/sdk/modalities", "modalityId", m.ModalityID.ValueString())
			switch lr.found {
			case existsYes:
				m.ID = m.ModalityID // keep the identifier populated even on a degraded read
				m.hydrate(lr.item)  // the LIST item is a full object — hydrate from it
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			case existsNo:
				resp.State.RemoveResource(ctx)
			case existsUnknown:
				if lr.authDenied() {
					authDenialError(&resp.Diagnostics, "modality "+m.ModalityID.ValueString(), lr.err)
					return
				}
				degradedReadWarning(&resp.Diagnostics, "modality "+m.ModalityID.ValueString(), err, lr)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			}
			return
		}
		resp.Diagnostics.AddError("Read modality failed", err.Error())
		return
	}
	m.ID = m.ModalityID
	m.hydrate(res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// resolveIsSensitive settles a Computed `is_sensitive` the plan left unknown or null. The request
// omitted it in exactly that case, and the service stores a missing `isSensitive` as false on create
// and on update (measured live 2026-12-02), so false is what the modality now holds.
func (m *modalityModel) resolveIsSensitive() {
	if m.IsSensitive.IsUnknown() || m.IsSensitive.IsNull() {
		m.IsSensitive = types.BoolValue(false)
	}
}

// hydrate copies the server state onto the model. Shared by the normal read and the
// LIST-fallback read so the two paths cannot drift. The managed fields live under
// `schema`, not at the top level, so drift shows up there.
func (m *modalityModel) hydrate(b map[string]any) {
	sch, ok := b["schema"].(map[string]any)
	if !ok {
		return
	}
	m.Type = refreshOptionalString(m.Type, sch["type"])
	m.Description = refreshOptionalString(m.Description, sch["description"])
	if v, ok := sch["isSensitive"].(bool); ok {
		m.IsSensitive = types.BoolValue(v)
	}
	if !m.PropertiesJSON.IsNull() && m.PropertiesJSON.ValueString() != "" {
		m.PropertiesJSON = refreshDeclaredJSON(m.PropertiesJSON, sch["properties"])
	}
	// Like properties_json, refreshed only when declared: an import would otherwise adopt the
	// service's defaults (isSensitive: false on every element) and plan a change to a config without them.
	if !m.ItemsJSON.IsNull() && m.ItemsJSON.ValueString() != "" {
		m.ItemsJSON = refreshDeclaredJSON(m.ItemsJSON, sch["items"])
	}
}

func (r *modalityResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m modalityModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid modality", err.Error())
		return
	}
	delete(body, "modalityId") // identifier is in the path
	if _, err := c.Do(ctx, "PATCH", "/sdk/modalities/"+m.ModalityID.ValueString(), body); err != nil {
		resp.Diagnostics.AddError("Update modality failed", err.Error())
		return
	}
	m.resolveIsSensitive()
	m.ID = m.ModalityID
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *modalityResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m modalityModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", "/sdk/modalities/"+m.ModalityID.ValueString(), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete modality failed", err.Error())
		}
	}
}

func (r *modalityResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("modality_id"), req, resp)
}
