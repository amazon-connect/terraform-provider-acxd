// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// analyticsTagResource manages an analytics tag (the sentiment labels attached to
// conversations and reported in analytics).
//
// Schema and validators are derived from analyticsTags.smithy. Exercised by the acceptance suite.
//
// Typed replacement for the generic fields_json passthrough. The whole shape is three
// scalars, so there was never a reason for it to be a blob.
type analyticsTagResource struct{ c *client.Client }

func NewAnalyticsTagResource() resource.Resource { return &analyticsTagResource{} }

// analyticsTagTypes is the AnalyticsTagType enum. Validated at plan time so a typo fails
// before the apply instead of producing an opaque server error.
var analyticsTagTypes = []string{"positive", "negative", "neutral"}

type analyticsTagModel struct {
	ID          types.String `tfsdk:"id"`
	WorkspaceID types.String `tfsdk:"workspace_id"`
	Name        types.String `tfsdk:"name"`
	Type        types.String `tfsdk:"type"`
	Description types.String `tfsdk:"description"`
}

func (r *analyticsTagResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_analytics_tag"
}

func (r *analyticsTagResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An analytics tag — a sentiment label applied to conversations and surfaced in analytics.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `name`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Tag name. Changing it replaces the tag.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"type": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Sentiment: `positive`, `negative` or `neutral`.",
				Validators:          []validator.String{stringOneOf(analyticsTagTypes...)},
			},
			"description": schema.StringAttribute{
				// @required with @length(max: 64) in the model — both enforced here so the
				// failure is a plan-time config error, not a mid-apply 400.
				Required:            true,
				MarkdownDescription: "Human description, max 64 characters.",
				Validators:          []validator.String{stringMaxLen(64)},
			},
		},
	}
}

func (r *analyticsTagResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (m *analyticsTagModel) body() map[string]any {
	return map[string]any{
		"name":        m.Name.ValueString(),
		"type":        m.Type.ValueString(),
		"description": m.Description.ValueString(),
	}
}

func (r *analyticsTagResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m analyticsTagModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if _, err := c.Do(ctx, "POST", "/sdk/analytics-tags", m.body()); err != nil {
		resp.Diagnostics.AddError("Create analytics_tag failed", err.Error())
		return
	}
	m.ID = m.Name
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *analyticsTagResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m analyticsTagModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/analytics-tags/"+m.Name.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		// A rejected credential fails the read outright. Letting it into the fallback below
		// would preserve state and report a clean plan for a workspace nothing was read from.
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "analytics_tag "+m.Name.ValueString(), err)
			return
		}
		// Same tri-state discipline as everywhere else: a failed check is not a deletion.
		if res != nil && (res.Status == 400 || res.Status == 403 || res.Status == 405) {
			lr := listFindErr(ctx, c, "/sdk/analytics-tags", "name", m.Name.ValueString())
			switch lr.found {
			case existsYes:
				// This is the ONLY read path that ever runs for analytics-tags: the domain
				// has no GET-by-id route (403 "Missing Authentication Token" = API Gateway's
				// reply for an unmatched route, verified), while LIST returns
				// the full object. Hydrating here is not a nicety — without it `terraform
				// import` produces a resource with only its name.
				m.ID = m.Name
				m.hydrate(lr.item)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			case existsNo:
				resp.State.RemoveResource(ctx)
			case existsUnknown:
				if lr.authDenied() {
					authDenialError(&resp.Diagnostics, "analytics_tag "+m.Name.ValueString(), lr.err)
					return
				}
				degradedReadWarning(&resp.Diagnostics, "analytics_tag "+m.Name.ValueString(), err, lr)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			}
			return
		}
		resp.Diagnostics.AddError("Read analytics_tag failed", err.Error())
		return
	}
	m.ID = m.Name
	// Refresh what we manage so a console edit becomes a visible diff.
	m.hydrate(res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// hydrate copies the server's fields onto the model. Shared by the normal read and the
// LIST-fallback read so the two paths cannot drift apart.
func (m *analyticsTagModel) hydrate(b map[string]any) {
	m.Type = refreshOptionalString(m.Type, b["type"])
	m.Description = refreshOptionalString(m.Description, b["description"])
}

func (r *analyticsTagResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m analyticsTagModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body := m.body()
	delete(body, "name") // identifier is in the path
	if _, err := c.Do(ctx, "PATCH", "/sdk/analytics-tags/"+m.Name.ValueString(), body); err != nil {
		resp.Diagnostics.AddError("Update analytics_tag failed", err.Error())
		return
	}
	m.ID = m.Name
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *analyticsTagResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m analyticsTagModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", "/sdk/analytics-tags/"+m.Name.ValueString(), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete analytics_tag failed", err.Error())
		}
	}
}

func (r *analyticsTagResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("name"), req, resp)
}
