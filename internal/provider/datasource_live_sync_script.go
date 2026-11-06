// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// Read-only access to live sync scripts.
//
// TWO DATA SOURCES BECAUSE THE SERVICE HAS TWO SHAPES, exactly as with applications: the LIST summary
// omits `steps` and `apiKey`, so a listing cannot reconstruct a script. Verified against the live
// service — a summary carries only `liveSyncScriptId`, `name`, `description`, `createdAt` and
// `updatedAt`.
//
//   - `data.acxd_live_sync_scripts` — discovery. Every script the workspace holds, summary fields only.
//   - `data.acxd_live_sync_script`  — one script's full shape, including `steps`.
//
// `api_key` is deliberately NOT exposed by either. A data source is the easiest way to leak a
// credential into somewhere it was never meant to be — an output, a template, a module's return value
// — and unlike the resource, nothing here needs it: whoever manages the script already has it in
// state. Reading someone else's script should not hand over the key to it.

import (
	"context"
	"net/url"
	"sort"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// --- data.acxd_live_sync_script ---------------------------------------------

type liveSyncScriptDataSource struct{ c *client.Client }

// NewLiveSyncScriptDataSource returns the data.acxd_live_sync_script factory.
func NewLiveSyncScriptDataSource() datasource.DataSource { return &liveSyncScriptDataSource{} }

type liveSyncScriptDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`

	Name             types.String `tfsdk:"name"`
	Description      types.String `tfsdk:"description"`
	MainLanguageCode types.String `tfsdk:"main_language_code"`
	LanguageCodes    types.List   `tfsdk:"language_codes"`
	StepsJSON        types.String `tfsdk:"steps_json"`
	MetadataJSON     types.String `tfsdk:"metadata_json"`
	CreatedAt        types.String `tfsdk:"created_at"`
	UpdatedAt        types.String `tfsdk:"updated_at"`
	UpdatedBy        types.String `tfsdk:"updated_by"`
}

func (d *liveSyncScriptDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_live_sync_script"
}

func (d *liveSyncScriptDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "One **live sync script** (the SDK's name for a console *Journey*), by id.\n\n" +
			"`api_key` is deliberately not exposed: a data source is the easiest route for a credential to " +
			"reach an output or a module return value, and reading someone else's script should not hand " +
			"over the key to it. The managing `acxd_live_sync_script` has it.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Script id (UUID).",
			},
			"name":               schema.StringAttribute{Computed: true, MarkdownDescription: "Script name."},
			"description":        schema.StringAttribute{Computed: true, MarkdownDescription: "Human description."},
			"main_language_code": schema.StringAttribute{Computed: true, MarkdownDescription: "Primary language."},
			"language_codes": schema.ListAttribute{
				Computed:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Languages the script serves.",
			},
			"steps_json": schema.StringAttribute{
				Computed: true,
				// JSON here, typed on the resource. A data source is read-only, so there is no
				// plan-time validation to buy by typing it, and a caller who wants one field is better
				// served by jsondecode than by a schema they have to match exactly.
				MarkdownDescription: "The script body as JSON. Typed on the `acxd_live_sync_script` resource, " +
					"where plan-time validation is worth having; here it is a document to read with `jsondecode`.",
			},
			"metadata_json": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Organisational metadata (`path`, `tags`) as JSON.",
			},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Last-modified timestamp."},
			"updated_by": schema.StringAttribute{Computed: true, MarkdownDescription: "Who last changed it."},
		},
	}
}

func (d *liveSyncScriptDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *liveSyncScriptDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m liveSyncScriptDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	// Escaped: the id is a path segment, so a character in it cannot change which route is called.
	res, err := c.Do(ctx, "GET", "/sdk/live-sync-scripts/"+url.PathEscape(m.ID.ValueString()), nil)
	if err != nil {
		// A data source errors rather than degrading: it has no prior state to protect, and
		// interpolating nulls into a configuration is worse than failing the plan.
		resp.Diagnostics.AddError("Read acxd_live_sync_script data source failed", err.Error())
		return
	}
	if res == nil {
		resp.Diagnostics.AddError("Read acxd_live_sync_script data source failed",
			"GET /sdk/live-sync-scripts/"+m.ID.ValueString()+" returned neither a response nor an error")
		return
	}
	m.Name = dsString(res.Body, "name")
	m.Description = dsString(res.Body, "description")
	m.MainLanguageCode = dsString(res.Body, "mainLanguageCode")
	m.LanguageCodes = dsStringList(ctx, stringsFromAnyPlain(res.Body["languageCodes"]))
	m.StepsJSON = sdkJSONString(res.Body["steps"])
	m.MetadataJSON = sdkJSONString(res.Body["metadata"])
	m.CreatedAt = sdkTimestampToString(res.Body["createdAt"])
	m.UpdatedAt = sdkTimestampToString(res.Body["updatedAt"])
	m.UpdatedBy = dsString(res.Body, "updatedBy")
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// stringsFromAnyPlain is stringsFromAny for the plain []string that dsStringList wants.
func stringsFromAnyPlain(v any) []string {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// --- data.acxd_live_sync_scripts --------------------------------------------

type liveSyncScriptsDataSource struct{ c *client.Client }

// NewLiveSyncScriptsDataSource returns the data.acxd_live_sync_scripts factory.
func NewLiveSyncScriptsDataSource() datasource.DataSource { return &liveSyncScriptsDataSource{} }

type liveSyncScriptSummaryModel struct {
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`
	Description types.String `tfsdk:"description"`
	CreatedAt   types.String `tfsdk:"created_at"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
}

type liveSyncScriptsDataSourceModel struct {
	WorkspaceID types.String                 `tfsdk:"workspace_id"`
	ID          types.String                 `tfsdk:"id"`
	Scripts     []liveSyncScriptSummaryModel `tfsdk:"scripts"`
}

func (d *liveSyncScriptsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_live_sync_scripts"
}

func (d *liveSyncScriptsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every **live sync script** in the workspace, summary fields only.\n\n" +
			"The service's list response omits `steps` and `api_key`, so this cannot reconstruct a script — " +
			"use `data.acxd_live_sync_script` with an id for the full shape. Same split as " +
			"`data.acxd_applications` and `data.acxd_application`.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Constant `live_sync_scripts`. Present because Terraform expects data sources to have an `id`.",
			},
			"scripts": schema.ListNestedAttribute{
				Computed: true,
				MarkdownDescription: "Scripts, sorted by name then id so the ordering is stable across runs " +
					"even when two share a name. Empty rather than null on an empty workspace, so `length` and " +
					"`for_each` work without a null guard.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id":          schema.StringAttribute{Computed: true, MarkdownDescription: "Script id (UUID)."},
					"name":        schema.StringAttribute{Computed: true, MarkdownDescription: "Script name."},
					"description": schema.StringAttribute{Computed: true, MarkdownDescription: "Human description."},
					"created_at":  schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp."},
					"updated_at":  schema.StringAttribute{Computed: true, MarkdownDescription: "Last-modified timestamp."},
				}},
			},
		},
	}
}

func (d *liveSyncScriptsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *liveSyncScriptsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m liveSyncScriptsDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	// dsListAll follows nextToken to completion, so a script on page two is not a false absence.
	items, err := dsListAll(ctx, c, "/sdk/live-sync-scripts")
	if err != nil {
		resp.Diagnostics.AddError("Read acxd_live_sync_scripts data source failed", err.Error())
		return
	}
	m.ID = types.StringValue("live_sync_scripts")
	m.Scripts = make([]liveSyncScriptSummaryModel, 0, len(items))
	for _, it := range items {
		m.Scripts = append(m.Scripts, liveSyncScriptSummaryModel{
			ID:          dsString(it, "liveSyncScriptId"),
			Name:        dsString(it, "name"),
			Description: dsString(it, "description"),
			CreatedAt:   sdkTimestampToString(it["createdAt"]),
			UpdatedAt:   sdkTimestampToString(it["updatedAt"]),
		})
	}
	sortSummariesByNameThenID(m.Scripts)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// sortSummariesByNameThenID gives the list a stable order. Names are not unique here any more than
// they are for applications, so id breaks the tie — otherwise two identically-named scripts could swap
// places between refreshes and show a diff on nothing.
func sortSummariesByNameThenID(in []liveSyncScriptSummaryModel) {
	sort.SliceStable(in, func(i, j int) bool {
		if in[i].Name.ValueString() != in[j].Name.ValueString() {
			return in[i].Name.ValueString() < in[j].Name.ValueString()
		}
		return in[i].ID.ValueString() < in[j].ID.ValueString()
	})
}
