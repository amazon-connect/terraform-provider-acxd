// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// workspaceDataSource reads ONE workspace by `name` or `id`.
//
// WHY THIS EXISTS ALONGSIDE data.acxd_workspaces, which already lists them: the plural returns every
// workspace the key can reach — 53 on the instance tested, most created by other people — and its own
// documentation has to warn "Not unique … check the length of your filter result rather than taking the
// first element". That is a discipline stated in prose and enforced nowhere.
//
// This encodes it instead. Two workspaces with the requested name is an ERROR, not a silent pick of
// whichever sorted first — because the consequence of guessing is deploying an application into another
// team's workspace.
type workspaceDataSource struct{ c *client.Client }

// NewWorkspaceDataSource returns the data.acxd_workspace factory.
func NewWorkspaceDataSource() datasource.DataSource { return &workspaceDataSource{} }

// canGetByID is true, but note GET /sdk/workspaces/{id} needs the SAME id in `x-workspace-id` to be
// authorized unless the key's own workspace is supplied — a workspace may authorize requests about
// itself. Name lookups go through the list, which any authorized workspace id can read.
var workspaceLookup = dsLookup{
	label: "workspace", typeName: "acxd_workspace", collection: "/sdk/workspaces",
	// `applicationId` on a workspace record IS the workspace id — the console's API name for it.
	// Accepting both is not laxity; it is the naming collision this provider spent a day on.
	idKeys: []string{"workspaceId", "applicationId", "id"}, nameKey: "name", canGetByID: true,
}

type workspaceDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`

	Tags      []types.String `tfsdk:"tags"`
	CreatedAt types.String   `tfsdk:"created_at"`
	UpdatedAt types.String   `tfsdk:"updated_at"`
}

func (d *workspaceDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace"
}

func (d *workspaceDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads **one** workspace by `name` or `id`.\n\n" +
			"Prefer this over filtering `data.acxd_workspaces`: the plural lists every workspace the key can " +
			"reach — 53 on the instance tested, most created by other people — and names are not unique. Here a duplicate " +
			"name is an **error**, because silently picking one could deploy an application into another team's " +
			"workspace.\n\n" +
			"Note `workspace_id` (the request context) and `id` (the workspace being looked up) are different " +
			"things, and need not match.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{Optional: true, Computed: true,
				MarkdownDescription: "Workspace UUID. Set exactly one of `id` or `name`. Read from `workspaceId`, " +
					"falling back to `applicationId` — on a workspace record the console's API calls the same value " +
					"`applicationId`."},
			"name": schema.StringAttribute{Optional: true, Computed: true,
				MarkdownDescription: "Workspace name. Set exactly one of `id` or `name`. **Not unique** — a duplicate is an error."},
			"tags": schema.ListAttribute{Computed: true, ElementType: types.StringType,
				MarkdownDescription: "Workspace tags. A bare list of strings, not key/value pairs — which is why " +
					"ACXD resources cannot be Tagris-tagged."},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Last-modification timestamp."},
		},
	}
}

func (d *workspaceDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *workspaceDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var m workspaceDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if !resp.Diagnostics.HasError() {
		workspaceLookup.validate(m.ID, m.Name, &resp.Diagnostics)
	}
}

func (d *workspaceDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m workspaceDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	body := workspaceLookup.fetch(ctx, c, m.ID.ValueString(), m.Name.ValueString(), &resp.Diagnostics)
	if body == nil {
		return
	}
	id := workspaceLookup.resolveID(body, m.ID.ValueString())
	if id == "" {
		resp.Diagnostics.AddError("Read acxd_workspace data source failed",
			fmt.Sprintf("Workspace %q was found but carries no workspaceId.", m.Name.ValueString()))
		return
	}
	m.ID = types.StringValue(id)
	m.Name = dsString(body, "name")
	m.CreatedAt = dsString(body, "createdAt")
	m.UpdatedAt = dsString(body, "updatedAt")

	tags := make([]types.String, 0)
	if raw, ok := body["tags"].([]any); ok {
		for _, t := range raw {
			if s, ok := t.(string); ok {
				tags = append(tags, types.StringValue(s))
			}
		}
	}
	m.Tags = tags
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
