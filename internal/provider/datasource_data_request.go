// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"net/url"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// dataRequestDataSource reads a data-request by its id.
//
// Two things carry over from the managed resource:
//
// - webhook_json is SENSITIVE. `environments.*.headers[]` holds auth material
// (our own application puts `x-nlx-shared-secret` there); the leak was
// that shared secret sitting in cleartext in terraform.tfstate. A data source
// writes to state too, so the same marking is required — and here it is the
// only defense, since a read can't choose not to fetch it.
// - request_schema / response_schema come back RAW, i.e. they may still contain
// the non-standard `isSensitive` keyword that the runtime AJV validator throws
// on. We deliberately do NOT strip it: this is a faithful read, and stripping
// would hide a live misconfiguration the operator needs to see. The strip
// belongs on the write path (client.StripSchemaKeyword), where it already is.
type dataRequestDataSource struct{ c *client.Client }

// NewDataRequestDataSource returns the data.acxd_data_request factory.
func NewDataRequestDataSource() datasource.DataSource { return &dataRequestDataSource{} }

type dataRequestDataSourceModel struct {
	WorkspaceID    types.String `tfsdk:"workspace_id"`
	ID             types.String `tfsdk:"id"`
	DataRequestID  types.String `tfsdk:"data_request_id"`
	Type           types.String `tfsdk:"type"`
	WebhookJSON    types.String `tfsdk:"webhook_json"`
	RequestSchema  types.String `tfsdk:"request_schema"`
	ResponseSchema types.String `tfsdk:"response_schema"`
	Description    types.String `tfsdk:"description"`
	Sensitive      types.Bool   `tfsdk:"sensitive"`
}

func (d *dataRequestDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_data_request"
}

func (d *dataRequestDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads an existing ACXD data-request by `data_request_id`. `webhook_json` is marked " +
			"sensitive because `environments.*.headers[]` typically carries shared secrets.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `data_request_id`.",
			},
			"data_request_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Data-request id to look up (e.g. `exampleGetPolicy`).",
			},
			"type": schema.StringAttribute{Computed: true, MarkdownDescription: "Data-request field type (e.g. `object`)."},
			"webhook_json": schema.StringAttribute{
				Computed: true,
				// Mirrors acxd_data_request.webhook_json: headers[] holds auth material, and
				// a data source persists to state exactly like a resource does. Sensitive
				// only suppresses CLI output — protect the state file itself with an
				// encrypted remote backend.
				Sensitive: true,
				MarkdownDescription: "Webhook config as JSON (`{implementation, method, version, sendContext, environments{…}}`). " +
					"Marked sensitive: `environments.*.headers[]` typically holds shared secrets.",
			},
			"request_schema": schema.StringAttribute{
				Computed: true,
				MarkdownDescription: "JSON Schema for the request payload, exactly as stored. NOTE: if this still contains the " +
					"non-standard `isSensitive` keyword, the runtime AJV strict-mode validator will throw at " +
					"conversation time — the provider only strips it on write.",
			},
			"response_schema": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "JSON Schema for the response, exactly as stored. Same `isSensitive` caveat as `request_schema`.",
			},
			"description": schema.StringAttribute{Computed: true, MarkdownDescription: "Human description as stored, max 200 characters. Null when the data-request has none."},
			"sensitive":   schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the SDK flags this data-request's payload as sensitive."},
		},
	}
}

func (d *dataRequestDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *dataRequestDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m dataRequestDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	drID := m.DataRequestID.ValueString()
	if drID == "" {
		resp.Diagnostics.AddError("Invalid acxd_data_request data source", "`data_request_id` must be a non-empty string.")
		return
	}
	res, err := c.Do(ctx, "GET", "/sdk/data-requests/"+url.PathEscape(drID), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.Diagnostics.AddError("Data request not found",
				fmt.Sprintf("No data-request with data_request_id %q exists in this workspace.", drID))
			return
		}
		resp.Diagnostics.AddError("Read acxd_data_request data source failed", err.Error())
		return
	}
	m.ID = types.StringValue(drID)
	m.DataRequestID = types.StringValue(drID)
	m.Type = dsString(res.Body, "type")
	m.WebhookJSON = dsJSONString(res.Body, "webhook")
	m.RequestSchema = dsJSONString(res.Body, "requestSchema")
	m.ResponseSchema = dsJSONString(res.Body, "responseSchema")
	m.Description = dsString(res.Body, "description")
	m.Sensitive = dsBool(res.Body, "sensitive")
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
