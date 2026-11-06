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

// applicationsDataSource lists every application in the workspace.
//
// This is the escape hatch for the two known the service failure modes: GET-by-id 400s
// on valid UUIDs, and duplicate identically-named shells (a side effect of
// CreateApplication returning 500 after succeeding). When
// `data.acxd_application` refuses an ambiguous name, this is where you find the
// right UUID.
//
// Only the summary fields are exposed. ListApplications returns
// ApplicationSummary, which by design omits `settings` and `flows`; surfacing
// those as always-null attributes here would just invite confusion — use
// `data.acxd_application` for one application's full shape.
type applicationsDataSource struct{ c *client.Client }

// NewApplicationsDataSource returns the data.acxd_applications factory.
func NewApplicationsDataSource() datasource.DataSource { return &applicationsDataSource{} }

type applicationSummaryModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
}

type applicationsDataSourceModel struct {
	WorkspaceID  types.String              `tfsdk:"workspace_id"`
	ID           types.String              `tfsdk:"id"`
	Applications []applicationSummaryModel `tfsdk:"applications"`
}

func (d *applicationsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_applications"
}

func (d *applicationsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Lists every application in the workspace (summary fields only — `ListApplications` " +
			"omits `settings` and `flows`). Use this to discover ids, and `data.acxd_application` for one " +
			"application's full configuration.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Constant `applications`. Present because Terraform expects data sources to have an `id`.",
			},
			"applications": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "All applications, sorted by name then id for a stable ordering.",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"id":          schema.StringAttribute{Computed: true, MarkdownDescription: "Application UUID."},
						"name":        schema.StringAttribute{Computed: true, MarkdownDescription: "Application name. Not unique: several entries can share one name, which is why `data.acxd_application` refuses an ambiguous name lookup and sends you here."},
						"description": schema.StringAttribute{Computed: true, MarkdownDescription: "Application description, as carried by the list summary."},
					},
				},
			},
		},
	}
}

func (d *applicationsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *applicationsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m applicationsDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	items, err := dsListAll(ctx, c, "/sdk/applications")
	if err != nil {
		resp.Diagnostics.AddError("Read acxd_applications data source failed", err.Error())
		return
	}
	// Empty, non-nil: an empty workspace must produce [] so `length(...)` and
	// for_each work, not a null that errors on iteration.
	out := make([]applicationSummaryModel, 0, len(items))
	for _, it := range items {
		id := firstString(it, "applicationId", "id")
		if id == "" {
			continue // no id → nothing a config could do with the entry
		}
		out = append(out, applicationSummaryModel{
			ID:          types.StringValue(id),
			Name:        dsString(it, "name"),
			Description: dsString(it, "description"),
		})
	}
	// The API doesn't promise an order. Sort by name, then id, so duplicate-named
	// shells still get a deterministic position instead of shuffling between runs.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name.ValueString() != out[j].Name.ValueString() {
			return out[i].Name.ValueString() < out[j].Name.ValueString()
		}
		return out[i].ID.ValueString() < out[j].ID.ValueString()
	})
	m.ID = types.StringValue("applications")
	m.Applications = out
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
