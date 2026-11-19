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

// contextVariableDataSource reads a context variable by name.
//
// WHY IT MATTERS MORE THAN IT LOOKS: flows reference context variables as `{Context.<name>}`, and an
// application BUILD validates those references — so a missing context variable makes the whole application
// structurally invalid, not just one flow. Asserting existence before the build is the difference
// between a failed `plan` and a failed deployment.
//
// LIST-AND-FILTER, BECAUSE THERE IS NO GET-BY-ID. `contextVariables` exposes only a collection GET;
// there is no `/sdk/context-variables/{name}` read route. `dsLookup` handles that with `canGetByID: false` — the list is walked and filtered.
//
// NAME-KEYED, no separate id: `structure ContextAttribute` has `name` as its key.
//
// Note the collection was renamed from `context-attributes` to `context-variables`; the old path now
// answers 403 as an unmatched route. Only the new one is used here.
type contextVariableDataSource struct{ c *client.Client }

// NewContextVariableDataSource returns the data.acxd_context_variable factory.
func NewContextVariableDataSource() datasource.DataSource { return &contextVariableDataSource{} }

var contextVariableLookup = dsLookup{
	label: "context variable", typeName: "acxd_context_variable", collection: "/sdk/context-variables",
	nameKey: "name", canGetByID: false,
}

type contextVariableDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`

	Type                         types.String `tfsdk:"type"`
	SchemaJSON                   types.String `tfsdk:"schema_json"`
	DisallowExternalModification types.Bool   `tfsdk:"disallow_external_modification"`
	CreatedAt                    types.String `tfsdk:"created_at"`
	UpdatedAt                    types.String `tfsdk:"updated_at"`
}

func (d *contextVariableDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_context_variable"
}

func (d *contextVariableDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads a context variable by `name`, so a configuration can assert one exists before an " +
			"application build depends on it.\n\n" +
			"Flows reference these as `{Context.<name>}` and the build **validates** those references, so a missing " +
			"context variable makes the application structurally invalid — not just the one flow that named it.\n\n" +
			"Resolved by listing and filtering, because the collection has **no GET-by-id route**.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{Computed: true,
				MarkdownDescription: "Same as `name`; the SDK keys context variables by name."},
			"name":        schema.StringAttribute{Required: true, MarkdownDescription: "Context variable name, as used in `{Context.<name>}`."},
			"type":        schema.StringAttribute{Computed: true, MarkdownDescription: "Declared value type."},
			"schema_json": schema.StringAttribute{Computed: true, MarkdownDescription: "The value schema as JSON. The service does not constrain its shape, so it stays JSON."},
			"disallow_external_modification": schema.BoolAttribute{Computed: true,
				MarkdownDescription: "When true the variable cannot be set from outside the conversation."},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Last-modification timestamp."},
		},
	}
}

func (d *contextVariableDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *contextVariableDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m contextVariableDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	body := contextVariableLookup.fetch(ctx, c, "", m.Name.ValueString(), &resp.Diagnostics)
	if body == nil {
		return
	}
	m.Name = dsString(body, "name")
	m.ID = m.Name
	m.Type = dsString(body, "type")
	m.SchemaJSON = dsJSONString(body, "schema")
	m.DisallowExternalModification = dsBool(body, "disallowExternalModification")
	m.CreatedAt = dsString(body, "createdAt")
	m.UpdatedAt = dsString(body, "updatedAt")
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
