// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"sort"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// workspacesDataSource lists workspaces.
//
// WHAT IT ACTUALLY RETURNS, AND WHY THAT IS SURPRISING. Not the workspace the provider is configured
// against — ALL of them. Observed live: one workspace id in `x-workspace-id` returned **53**
// workspaces, most created by other people on the same Connect instance.
//
// 53, not 29. A hand-rolled curl against /sdk/workspaces reported 29, and that was a SINGLE PAGE —
// the collection paginates and this data source walks it via dsListAll. Worth keeping as a caution:
// any count taken from one unpaginated request is a lower bound, not a total. So an `x-api-key` is authorized at something
// broader than a workspace (a team, presumably `teamId`, which the console reports as the Connect
// instance ARN), and `x-workspace-id` selects a working context rather than bounding what you can see.
//
// Two consequences worth stating plainly, because they cut in opposite directions:
//
// - USEFUL: one workspace id is enough to discover every other one. That is what makes this data
// source worth having, and it means `acxd_workspace`'s output can be looked up by name later
// instead of being pasted between root modules by hand.
// - HAZARDOUS: a `for_each` over this list spans colleagues' workspaces. Nothing here filters,
// because filtering silently would be worse — see the schema description. The acceptance
// sweeper is barred from workspaces entirely for the same reason (accProbes, nameKeys: nil).
//
// IT DOES BOOTSTRAP, now that `GET /sdk/workspaces` is team-scoped. Reading it needs only a token and
// a region — verified with `provider "acxd" {}` and no workspace configured anywhere, returning 57
// workspaces. Terraform also permits a PROVIDER BLOCK to depend on a data source, unlike a managed
// resource, so `workspace_id = data.acxd_workspaces.all...` in the provider block is legal where
// referencing `acxd_workspace` is a cycle. Filter by name if you do that: the list spans other teams.
type workspacesDataSource struct{ c *client.Client }

// NewWorkspacesDataSource returns the data.acxd_workspaces factory.
func NewWorkspacesDataSource() datasource.DataSource { return &workspacesDataSource{} }

type workspaceSummaryModel struct {
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	CreatedAt types.String `tfsdk:"created_at"`
	UpdatedAt types.String `tfsdk:"updated_at"`
}

type workspacesDataSourceModel struct {
	WorkspaceID types.String            `tfsdk:"workspace_id"`
	ID          types.String            `tfsdk:"id"`
	Workspaces  []workspaceSummaryModel `tfsdk:"workspaces"`
}

func (d *workspacesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspaces"
}

func (d *workspacesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Lists workspaces reachable by the configured API key, so a workspace id can be " +
			"looked up by name instead of copied out of the console.\n\n" +
			"**This lists every workspace the key can reach, not just the configured one.** On the account we " +
			"tested, a single workspace id returned **53** workspaces, all on the same Connect instance and most " +
			"created by other people. The key " +
			"is authorized more broadly than one workspace, and `x-workspace-id` selects a context rather than a " +
			"boundary. Filter by name before acting on the result, and never `for_each` over it unfiltered.\n\n" +
			"**It needs no `workspace_id` of its own**, so it can be used to discover one: " +
			"`GET /sdk/workspaces` is team-scoped and answers with a token alone. Terraform permits a provider " +
			"block to depend on a data source (unlike a managed resource), so this can feed one — filter by name " +
			"if you do, since the list spans other teams.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Constant `workspaces`. Present because Terraform expects data sources to have an `id`.",
			},
			"workspaces": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "All reachable workspaces, sorted by name then id for a stable ordering.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id": schema.StringAttribute{Computed: true,
							MarkdownDescription: "Workspace UUID — the value `x-workspace-id` and the provider's " +
								"`workspace_id` argument want. Read from `workspaceId`, falling back to " +
								"`applicationId`: on a *workspace* record that field carries the workspace's own " +
								"id, which is the naming collision behind this provider's longest debugging session.",
						},
						"name": schema.StringAttribute{Computed: true,
							MarkdownDescription: "Workspace name. **Not unique** — the service enforces no uniqueness, " +
								"so a name lookup can legitimately match more than one workspace. Check the length of " +
								"your filter result rather than taking the first element.",
						},
						"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp, when the listing carries one."},
						"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Last-modification timestamp, when the listing carries one."},
					},
				},
			},
		},
	}
}

func (d *workspacesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *workspacesDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m workspacesDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	items, err := dsListAll(ctx, c, "/sdk/workspaces")
	if err != nil {
		resp.Diagnostics.AddError("Read acxd_workspaces data source failed", err.Error())
		return
	}
	// Empty, non-nil: an empty result must produce [] so `length(...)` and `for_each` work rather
	// than erroring on a null.
	out := make([]workspaceSummaryModel, 0, len(items))
	for _, it := range items {
		// `applicationId` on a workspace record IS the workspace id. Accepting both names is not
		// laxity: the SDK model says workspaceId, the console's API says applicationId, and a
		// listing that changed which one it used would otherwise silently return no ids at all.
		id := firstString(it, "workspaceId", "applicationId", "id")
		if id == "" {
			continue // no id → nothing a config could do with the entry
		}
		out = append(out, workspaceSummaryModel{
			ID:        types.StringValue(id),
			Name:      dsString(it, "name"),
			CreatedAt: dsString(it, "createdAt"),
			UpdatedAt: dsString(it, "updatedAt"),
		})
	}
	// The API promises no order. Sort by name then id so identically-named workspaces still hold a
	// deterministic position instead of shuffling between runs.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name.ValueString() != out[j].Name.ValueString() {
			return out[i].Name.ValueString() < out[j].Name.ValueString()
		}
		return out[i].ID.ValueString() < out[j].ID.ValueString()
	})
	m.ID = types.StringValue("workspaces")
	m.Workspaces = out
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
