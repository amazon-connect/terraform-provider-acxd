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

// programmaticUserDataSource reads a machine identity by `name` or `id`.
//
// WHY, given nothing in a config references a user id: it answers "does this identity exist, and what
// reach does it have?" — which is an audit question, and the resource it mirrors is the one where
// getting reach wrong is a security problem rather than an inconvenience. A `check` block asserting
// that a CI identity is still `workspace_roles`-scoped and has not been widened to `administrator`
// out of band is a real use for it.
//
// IT DELIBERATELY EXPOSES NO TOKENS. Tokens hang off `/sdk/programmatic-users/{id}/api-tokens` and are
// not read here, for the same reason there is no `acxd_api_token` resource: a token's secret would land
// in state. `has_account_role` reports the union variant without the provider having to model it twice.
type programmaticUserDataSource struct{ c *client.Client }

// NewProgrammaticUserDataSource returns the data.acxd_programmatic_user factory.
func NewProgrammaticUserDataSource() datasource.DataSource { return &programmaticUserDataSource{} }

var programmaticUserLookup = dsLookup{
	label: "programmatic user", typeName: "acxd_programmatic_user", collection: "/sdk/programmatic-users",
	idKeys: []string{"userId", "id"}, nameKey: "name", canGetByID: true,
}

type programmaticUserDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`

	AccountRole        types.String `tfsdk:"account_role"`
	WorkspaceRolesJSON types.String `tfsdk:"workspace_roles_json"`
	TeamID             types.String `tfsdk:"team_id"`
	CreatedAt          types.String `tfsdk:"created_at"`
	UpdatedAt          types.String `tfsdk:"updated_at"`
}

func (d *programmaticUserDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_programmatic_user"
}

func (d *programmaticUserDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads a machine identity by `name` or `id` — an audit read rather than a reference " +
			"lookup, since nothing in a configuration takes a user id.\n\n" +
			"Useful in a `check` block: assert that a CI identity is still scoped by `workspace_roles` and has not " +
			"been widened to `account_role = \"administrator\"` out of band.\n\n" +
			"**API tokens are not exposed.** They are a separate sub-resource and reading them here would put a " +
			"credential in state — the same reason there is no `acxd_api_token` resource.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{Optional: true, Computed: true,
				MarkdownDescription: "Identity UUID, returned as `userId`. Set exactly one of `id` or `name`."},
			"name": schema.StringAttribute{Optional: true, Computed: true,
				MarkdownDescription: "Identity name. Set exactly one of `id` or `name`. Not unique server-side, so an ambiguous name errors."},
			"account_role": schema.StringAttribute{Computed: true,
				MarkdownDescription: "`administrator` when the identity has account-wide reach, **null when it is scoped " +
					"by `workspace_roles_json` instead**. `roleConfig` is a union, so exactly one of the two is ever set."},
			"workspace_roles_json": schema.StringAttribute{Computed: true,
				MarkdownDescription: "Per-workspace grants as JSON — `[{workspaceId, role|roleId}]` — or null when " +
					"`account_role` is set instead. JSON rather than typed because a data source has no config to " +
					"mirror, so there is no diff to keep readable."},
			"team_id":    schema.StringAttribute{Computed: true, MarkdownDescription: "The Connect instance ARN this identity belongs to. See `data.acxd_team`."},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Last-modification timestamp."},
		},
	}
}

func (d *programmaticUserDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *programmaticUserDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var m programmaticUserDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if !resp.Diagnostics.HasError() {
		programmaticUserLookup.validate(m.ID, m.Name, &resp.Diagnostics)
	}
}

func (d *programmaticUserDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m programmaticUserDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	body := programmaticUserLookup.fetch(ctx, c, m.ID.ValueString(), m.Name.ValueString(), &resp.Diagnostics)
	if body == nil {
		return
	}
	id := programmaticUserLookup.resolveID(body, m.ID.ValueString())
	if id == "" {
		resp.Diagnostics.AddError("Read acxd_programmatic_user data source failed",
			fmt.Sprintf("Identity %q was found but carries no userId.", m.Name.ValueString()))
		return
	}
	m.ID = types.StringValue(id)
	m.Name = dsString(body, "name")
	m.TeamID = dsString(body, "teamId")
	m.CreatedAt = dsString(body, "createdAt")
	m.UpdatedAt = dsString(body, "updatedAt")

	// roleConfig is a union: report whichever variant the server holds, and leave the other null so a
	// `check` block can tell "account-wide" from "scoped" without parsing.
	m.AccountRole = types.StringNull()
	m.WorkspaceRolesJSON = types.StringNull()
	if rc, ok := body["roleConfig"].(map[string]any); ok {
		if v, ok := rc["accountRole"].(string); ok && v != "" {
			m.AccountRole = types.StringValue(v)
		}
		if _, ok := rc["workspaceRoles"]; ok {
			m.WorkspaceRolesJSON = dsJSONString(rc, "workspaceRoles")
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
