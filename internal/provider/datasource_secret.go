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

// secretDataSource reads a secret's METADATA by name. It never reads the value.
//
// NAME-KEYED, NO ID. `structure Secret` has no id member at all — `name` is the key — so unlike
// guardrails or roles there is no name→UUID resolution to do. The value is therefore existence and
// shape, not reference resolution.
//
// WHICH IS STILL WORTH HAVING: a data-request webhook that references a missing secret fails at
// RUNTIME, mid-conversation, not at apply. A `check` block asserting the secret exists before the
// build turns that into a plan-time failure.
//
// `secret_value` IS DELIBERATELY ABSENT, and this is the whole design constraint. Anything a data
// source returns is written to Terraform state in cleartext, and state usually lives in a bucket
// readable by anyone who can run the pipeline. Exposing it would take one secret and copy it into every
// state file that reads it — so this data source is limited to metadata even if the API were to return
// the value. `is_sensitive` reports the service's own flag; it is not a substitute for the value.
type secretDataSource struct{ c *client.Client }

// NewSecretDataSource returns the data.acxd_secret factory.
func NewSecretDataSource() datasource.DataSource { return &secretDataSource{} }

// No idKeys: the collection is keyed by name, so `id` is not offered at all and dsLookup.validate
// rejects it with an explanation rather than silently ignoring it.
var secretLookup = dsLookup{
	label: "secret", typeName: "acxd_secret", collection: "/sdk/secrets",
	nameKey: "name", canGetByID: false,
}

type secretDataSourceModel struct {
	WorkspaceID types.String `tfsdk:"workspace_id"`
	ID          types.String `tfsdk:"id"`
	Name        types.String `tfsdk:"name"`

	Description types.String `tfsdk:"description"`
	IsSensitive types.Bool   `tfsdk:"is_sensitive"`
	CreatedAt   types.String `tfsdk:"created_at"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
	UpdatedBy   types.String `tfsdk:"updated_by"`
}

func (d *secretDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_secret"
}

func (d *secretDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads a secret's **metadata** by `name`. Secrets are keyed by name — the shape has no " +
			"id — so there is nothing to resolve; the point is asserting the secret exists.\n\n" +
			"That matters because a data-request webhook referencing a missing secret fails at **runtime**, " +
			"mid-conversation, rather than at apply. A `check` block here moves that failure to `plan`.\n\n" +
			"**The secret value is not exposed and never will be.** Everything a data source returns is written " +
			"to Terraform state in cleartext, so reading it would copy the secret into every state file that " +
			"touched it.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{Computed: true,
				MarkdownDescription: "Same as `name`. Present because Terraform expects data sources to have an `id`; " +
					"secrets have no separate identifier."},
			"name":        schema.StringAttribute{Required: true, MarkdownDescription: "Secret name — the only key this collection has."},
			"description": schema.StringAttribute{Computed: true, MarkdownDescription: "Secret description as stored."},
			"is_sensitive": schema.BoolAttribute{Computed: true,
				MarkdownDescription: "The service's own sensitivity flag, which controls whether the value is masked in " +
					"logs and the console. It says nothing about the value, which this data source does not read."},
			"created_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Creation timestamp."},
			"updated_at": schema.StringAttribute{Computed: true, MarkdownDescription: "Last-modification timestamp."},
			"updated_by": schema.StringAttribute{Computed: true, MarkdownDescription: "Principal the service recorded for the last change."},
		},
	}
}

func (d *secretDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *secretDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m secretDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	body := secretLookup.fetch(ctx, c, "", m.Name.ValueString(), &resp.Diagnostics)
	if body == nil {
		return
	}
	m.Name = dsString(body, "name")
	m.ID = m.Name
	m.Description = dsString(body, "description")
	m.IsSensitive = dsBool(body, "isSensitive")
	m.CreatedAt = dsString(body, "createdAt")
	m.UpdatedAt = dsString(body, "updatedAt")
	m.UpdatedBy = dsString(body, "updatedBy")
	// NOTE: `secretValue` is intentionally not copied out of `body`, even if present.
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
