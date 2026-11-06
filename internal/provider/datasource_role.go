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

// roleDataSource reads a role by `name` or `id`.
//
// WHY: `acxd_programmatic_user.workspace_roles[].role_id` takes a role UUID, and that is the provider's
// least-privilege path. Today it only works for roles Terraform created; this lets a config grant a
// machine identity one of the roles that already exist — including the built-ins, which Terraform can
// never own. Roles are TEAM-level, so this reads the same set from any workspace.
type roleDataSource struct{ c *client.Client }

// NewRoleDataSource returns the data.acxd_role factory.
func NewRoleDataSource() datasource.DataSource { return &roleDataSource{} }

var roleLookup = dsLookup{
	label: "role", typeName: "acxd_role", collection: "/sdk/roles",
	idKeys: []string{"roleId", "id"}, nameKey: "name", canGetByID: true,
}

type roleDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`

	Type            types.String   `tfsdk:"type"`
	Description     types.String   `tfsdk:"description"`
	PermissionIDs   []types.String `tfsdk:"permission_ids"`
	PermissionsJSON types.String   `tfsdk:"permissions_json"`
	CreatedAt       types.String   `tfsdk:"created_at"`
	UpdatedAt       types.String   `tfsdk:"updated_at"`
}

func (d *roleDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_role"
}

func (d *roleDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads a role by `name` or `id`, so `acxd_programmatic_user.workspace_roles[].role_id` " +
			"can reference a role Terraform did not create — including the built-ins, which it never can.\n\n" +
			"**Roles are team-level, not workspace-level**, so this returns the same set from every workspace on " +
			"the Connect instance.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{Optional: true, Computed: true,
				MarkdownDescription: "Role UUID. Set exactly one of `id` or `name`. Feed this to `workspace_roles[].role_id`."},
			"name": schema.StringAttribute{Optional: true, Computed: true,
				MarkdownDescription: "Role name. Set exactly one of `id` or `name`. Not unique server-side, so an ambiguous name errors."},
			"type":        schema.StringAttribute{Computed: true, MarkdownDescription: "Product surface: `studio`, `voicecompass` or `voiceinsights`."},
			"description": schema.StringAttribute{Computed: true, MarkdownDescription: "Role description as stored."},
			"permission_ids": schema.ListAttribute{Computed: true, ElementType: types.StringType,
				MarkdownDescription: "The `permission_id`s this role grants or denies, in service order. **Effects are not " +
					"distinguished here** — use `permissions_json` when the allow/deny split matters. Note these are " +
					"ACXD permission strings, not IAM actions; see `data.acxd_role_permissions`."},
			"permissions_json": schema.StringAttribute{Computed: true,
				MarkdownDescription: "The full permission list as JSON, including `effect` and any `conditionId`. Read with `jsondecode()`."},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Last-modification timestamp."},
		},
	}
}

func (d *roleDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *roleDataSource) ValidateConfig(ctx context.Context, req datasource.ValidateConfigRequest, resp *datasource.ValidateConfigResponse) {
	var m roleDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if !resp.Diagnostics.HasError() {
		roleLookup.validate(m.ID, m.Name, &resp.Diagnostics)
	}
}

func (d *roleDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m roleDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	body := roleLookup.fetch(ctx, c, m.ID.ValueString(), m.Name.ValueString(), &resp.Diagnostics)
	if body == nil {
		return
	}
	id := roleLookup.resolveID(body, m.ID.ValueString())
	if id == "" {
		resp.Diagnostics.AddError("Read acxd_role data source failed",
			fmt.Sprintf("Role %q was found but carries no roleId, so nothing can reference it.", m.Name.ValueString()))
		return
	}
	m.ID = types.StringValue(id)
	m.Name = dsString(body, "name")
	m.Type = dsString(body, "type")
	m.Description = dsString(body, "description")
	m.CreatedAt = dsString(body, "createdAt")
	m.UpdatedAt = dsString(body, "updatedAt")
	m.PermissionsJSON = dsJSONString(body, "permissions")

	// Empty, non-nil: a role with no permissions is legitimate (the built-in ReadOnlyAnalyst returns
	// an empty list), so this must be [] rather than null for length()/contains() to work.
	ids := make([]types.String, 0)
	if raw, ok := body["permissions"].([]any); ok {
		for _, it := range raw {
			if pm, ok := it.(map[string]any); ok {
				if pid, _ := pm["permissionId"].(string); pid != "" {
					ids = append(ids, types.StringValue(pid))
				}
			}
		}
	}
	m.PermissionIDs = ids
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
