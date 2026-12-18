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

// workspaceLanguagesDataSource reads a workspace's language list (GetWorkspaceLanguages) without
// managing it. It is for configurations that own a workspace's content but not its administration,
// the split the accelerator draws: they can read the languages, check their flows against them, and
// leave the list to whoever owns acxd_workspace_languages.
type workspaceLanguagesDataSource struct{ c *client.Client }

// NewWorkspaceLanguagesDataSource returns the data.acxd_workspace_languages factory.
func NewWorkspaceLanguagesDataSource() datasource.DataSource { return &workspaceLanguagesDataSource{} }

type workspaceLanguagesDataSourceModel struct {
	WorkspaceID   types.String `tfsdk:"workspace_id"`
	ID            types.String `tfsdk:"id"`
	LanguageCodes types.Set    `tfsdk:"language_codes"`
}

func (d *workspaceLanguagesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_languages"
}

func (d *workspaceLanguagesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads the languages a workspace supports without managing them. Useful where one team " +
			"owns the workspace's administration (`acxd_workspace_languages`) and another its content, which can then " +
			"check its flows' languages against the list, for example in a `check` block.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id":           schema.StringAttribute{Computed: true, MarkdownDescription: "The workspace id."},
			"language_codes": schema.SetAttribute{Computed: true, ElementType: types.StringType,
				MarkdownDescription: "The workspace's languages."},
		},
	}
}

func (d *workspaceLanguagesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *workspaceLanguagesDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m workspaceLanguagesDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/languages", nil)
	if err != nil {
		resp.Diagnostics.AddError("Read workspace languages failed", err.Error())
		return
	}
	raw, _ := res.Body["languageCodes"].([]any)
	codes := make([]string, 0, len(raw))
	for _, x := range raw {
		if s, ok := x.(string); ok {
			codes = append(codes, s)
		}
	}
	sort.Strings(codes)
	set, diags := types.SetValueFrom(ctx, types.StringType, codes)
	resp.Diagnostics.Append(diags...)
	m.LanguageCodes = set
	m.ID = types.StringValue(c.WorkspaceID())
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
