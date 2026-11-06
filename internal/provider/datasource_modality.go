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

// modalityDataSource reads a modality by id.
//
// ID-ONLY, AND UNIQUELY SO IN THIS PROVIDER. `structure Modality` has `modalityId`, `schema` and
// timestamps — and no `name`. So there is no name lookup to offer, and `dsLookup.validate` rejects a
// `name` argument with an explanation rather than ignoring it.
//
// The id is CALLER-SUPPLIED, so this is not a reference-resolution data source: you already know the
// id. Its purpose is the same as `data.acxd_flow`'s — reading the schema of a modality built in the
// console, so it can be adopted or mirrored without retyping a recursive structure by hand.
//
// `schema_json` stays JSON because `ModalitySchema` is RECURSIVE (`properties` maps to more
// `ModalitySchema`, as does `items`). Terraform's type system cannot express that at all, which is the
// same reason `acxd_modality.properties_json` is JSON on the resource side.
type modalityDataSource struct{ c *client.Client }

// NewModalityDataSource returns the data.acxd_modality factory.
func NewModalityDataSource() datasource.DataSource { return &modalityDataSource{} }

// No nameKey: the shape has no name member.
var modalityLookup = dsLookup{
	label: "modality", typeName: "acxd_modality", collection: "/sdk/modalities",
	idKeys: []string{"modalityId", "id"}, canGetByID: true,
}

type modalityDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`

	SchemaJSON  types.String `tfsdk:"schema_json"`
	Type        types.String `tfsdk:"type"`
	Description types.String `tfsdk:"description"`
	IsSensitive types.Bool   `tfsdk:"is_sensitive"`
	CreatedAt   types.String `tfsdk:"created_at"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
}

func (d *modalityDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_modality"
}

func (d *modalityDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads a modality by `id`. **There is no `name` argument** — the shape has no name " +
			"member, so the id is the only key.\n\n" +
			"Ids are caller-supplied, so this is not a name→id lookup like `data.acxd_guardrail`. Its purpose is " +
			"reading the schema of a modality built in the console, so a recursive structure need not be retyped " +
			"by hand.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id":           schema.StringAttribute{Required: true, MarkdownDescription: "Modality id, as supplied when it was created."},
			"schema_json": schema.StringAttribute{Computed: true,
				MarkdownDescription: "The full modality schema as JSON. **Recursive** — `properties` maps to further " +
					"schemas, as does `items` — which Terraform's type system cannot express, so it stays JSON. " +
					"Read it with `jsondecode()`."},
			"type":        schema.StringAttribute{Computed: true, MarkdownDescription: "Top-level schema type, lifted out of `schema_json` for convenience."},
			"description": schema.StringAttribute{Computed: true, MarkdownDescription: "Top-level schema description, lifted out of `schema_json`."},
			"is_sensitive": schema.BoolAttribute{Computed: true,
				MarkdownDescription: "The schema's own sensitivity flag, lifted out of `schema_json`. Controls masking of captured values."},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Last-modification timestamp."},
		},
	}
}

func (d *modalityDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *modalityDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m modalityDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	body := modalityLookup.fetch(ctx, c, m.ID.ValueString(), "", &resp.Diagnostics)
	if body == nil {
		return
	}
	m.ID = types.StringValue(modalityLookup.resolveID(body, m.ID.ValueString()))
	m.SchemaJSON = dsJSONString(body, "schema")
	m.CreatedAt = dsString(body, "createdAt")
	m.UpdatedAt = dsString(body, "updatedAt")

	// Lift the three scalars out of the nested schema so the common case needs no jsondecode().
	m.Type = types.StringNull()
	m.Description = types.StringNull()
	m.IsSensitive = types.BoolNull()
	if sch, ok := body["schema"].(map[string]any); ok {
		m.Type = dsString(sch, "type")
		m.Description = dsString(sch, "description")
		m.IsSensitive = dsBool(sch, "isSensitive")
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
