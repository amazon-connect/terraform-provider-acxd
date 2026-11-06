// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// analyticsTagDataSource reads an analytics tag by name.
//
// TWO API FACTS SHAPE THIS ENTIRELY:
//
// 1. THERE IS NO GET-BY-ID, and no id either — live records carry no id key at all, and the shape
// (`AnalyticsTagEntry`) is keyed by `name`, so
// this resolves by listing and filtering. `dsLookup` carries that as `canGetByID: false`.
// 2. `isSystemTag` DISTINGUISHES BUILT-INS FROM YOURS, and that is the most useful thing here:
// system tags cannot be managed by `acxd_analytics_tag`, so a config that tries will fail. Reading
// the flag first is how you find out which kind you are looking at.
//
// WHY IT IS WORTH HAVING despite the name being the key: guardrail rules and flow nodes attach tags by
// name, and a typo attaches a tag that does not exist rather than failing — so nothing reports the
// mistake until someone wonders why a dashboard is empty. A `check` block closes that.
type analyticsTagDataSource struct{ c *client.Client }

// NewAnalyticsTagDataSource returns the data.acxd_analytics_tag factory.
func NewAnalyticsTagDataSource() datasource.DataSource { return &analyticsTagDataSource{} }

var analyticsTagLookup = dsLookup{
	label: "analytics tag", typeName: "acxd_analytics_tag", collection: "/sdk/analytics-tags",
	nameKey: "name", canGetByID: false,
}

type analyticsTagDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`

	Type        types.String `tfsdk:"type"`
	Description types.String `tfsdk:"description"`
	IsSystemTag types.Bool   `tfsdk:"is_system_tag"`
	CreatedAt   types.String `tfsdk:"created_at"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
}

func (d *analyticsTagDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_analytics_tag"
}

func (d *analyticsTagDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads an analytics tag by `name`. Guardrail rules and flow nodes attach tags **by name**, " +
			"and a typo attaches a tag that does not exist rather than failing — so the mistake surfaces later as an " +
			"empty dashboard. A `check` block against this closes that gap.\n\n" +
			"`is_system_tag` is the most useful field: built-in tags cannot be managed by `acxd_analytics_tag`, so " +
			"reading the flag tells you whether a tag is yours to change.\n\n" +
			"Resolved by listing and filtering: the collection has **no GET-by-id route**, and its records carry no " +
			"id at all — `name` is the key.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{Computed: true,
				MarkdownDescription: "Same as `name`. Analytics tags have no identifier of their own."},
			"name":        schema.StringAttribute{Required: true, MarkdownDescription: "Tag name, as attached from guardrail rules and flow nodes."},
			"type":        schema.StringAttribute{Computed: true, MarkdownDescription: "Tag type as the service classifies it."},
			"description": schema.StringAttribute{Computed: true, MarkdownDescription: "Tag description as stored."},
			"is_system_tag": schema.BoolAttribute{Computed: true,
				MarkdownDescription: "True for built-in tags, which **cannot** be managed by `acxd_analytics_tag`. " +
					"Check this before writing a resource for a tag you found in the console."},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Last-modification timestamp."},
		},
	}
}

func (d *analyticsTagDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *analyticsTagDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m analyticsTagDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	body := analyticsTagLookup.fetch(ctx, c, "", m.Name.ValueString(), &resp.Diagnostics)
	if body == nil {
		return
	}
	m.Name = dsString(body, "name")
	m.ID = m.Name
	m.Type = dsString(body, "type")
	m.Description = dsString(body, "description")
	m.IsSystemTag = dsBool(body, "isSystemTag")
	m.CreatedAt = dsString(body, "createdAt")
	m.UpdatedAt = dsString(body, "updatedAt")
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
