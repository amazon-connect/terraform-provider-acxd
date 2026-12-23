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

// slotTypeDataSource reads a custom slot type by its id.
//
// `values[].value_id` is the load-bearing field here (
// "slot-type valueId regeneration"): flow `user_choice` conditions reference a
// value by its server-assigned valueId as a constant, and recreating the slot type
// regenerates those ids — the picker then loops forever. Reading the live valueIds
// is how you recover the values to pin into an `acxd_slot_type` config before
// touching a slot type that live flows already route on.
type slotTypeDataSource struct{ c *client.Client }

// NewSlotTypeDataSource returns the data.acxd_slot_type factory.
func NewSlotTypeDataSource() datasource.DataSource { return &slotTypeDataSource{} }

type slotTypeDSValueModel struct {
	Value    types.String `tfsdk:"value"`
	ValueID  types.String `tfsdk:"value_id"`
	Synonyms types.List   `tfsdk:"synonyms"`
	// Mirrors the resource's value fields.
	SkipTraining    types.Bool   `tfsdk:"skip_training"`
	SkipTranslation types.Bool   `tfsdk:"skip_translation"`
	ChoicePayload   types.String `tfsdk:"choice_payload"`
}

type slotTypeDataSourceModel struct {
	WorkspaceID types.String           `tfsdk:"workspace_id"`
	ID          types.String           `tfsdk:"id"`
	SlotTypeID  types.String           `tfsdk:"slot_type_id"`
	Description types.String           `tfsdk:"description"`
	Sensitive   types.Bool             `tfsdk:"sensitive"`
	Values      []slotTypeDSValueModel `tfsdk:"values"`
	// MainLanguageCode mirrors acxd_slot_type.main_language_code; null for a slot type stored without one.
	MainLanguageCode types.String `tfsdk:"main_language_code"`
}

func (d *slotTypeDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_slot_type"
}

func (d *slotTypeDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads a custom slot type by `slot_type_id`. Exposes each value's server-assigned " +
			"`value_id` so you can pin them into an `acxd_slot_type` config — recreating a slot type regenerates " +
			"valueIds and breaks flow `slot_value_id` routing.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Same as `slot_type_id`.",
			},
			"slot_type_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Alpha-only slot type id, 3-100 chars.",
			},
			"description": schema.StringAttribute{Computed: true, MarkdownDescription: "Slot type description as stored, max 200 characters."},
			"sensitive":   schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether captured values are treated as sensitive."},
			"main_language_code": schema.StringAttribute{Computed: true, MarkdownDescription: "The language the values are written in. Null for a " +
				"slot type stored without one, which the service will not translate."},
			"values": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Enumerated values in the order the SDK returns them (flow routing references `value_id`, not position).",
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"value": schema.StringAttribute{Computed: true, MarkdownDescription: "The canonical value a caller must say (or say a synonym of). Copy this verbatim into an `acxd_slot_type` value alongside its `value_id`."},
						"value_id": schema.StringAttribute{
							Computed:            true,
							MarkdownDescription: "Server-assigned valueId referenced by flow `slot_value_id` conditions. Pin this when re-declaring the slot type.",
						},
						"synonyms": schema.ListAttribute{
							Computed:            true,
							ElementType:         types.StringType,
							MarkdownDescription: "Alternative phrasings that resolve to `value`. Empty (not null) when the value declares none, so `length(...)` works either way.",
						},
						"skip_training":    schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether this value is left out of NLU training. Null when the service holds no value."},
						"skip_translation": schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether this value is left out of translation. Null when the service holds no value."},
						"choice_payload":   schema.StringAttribute{Computed: true, MarkdownDescription: "Payload returned when a customer picks this value from a choice list. Null when unset."},
					},
				},
			},
		},
	}
}

func (d *slotTypeDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *slotTypeDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m slotTypeDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	stID := m.SlotTypeID.ValueString()
	if stID == "" {
		resp.Diagnostics.AddError("Invalid acxd_slot_type data source", "`slot_type_id` must be a non-empty string.")
		return
	}
	res, err := c.Do(ctx, "GET", "/sdk/slot-types/"+url.PathEscape(stID), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.Diagnostics.AddError("Slot type not found",
				fmt.Sprintf("No slot type with slot_type_id %q exists in this workspace.", stID))
			return
		}
		resp.Diagnostics.AddError("Read acxd_slot_type data source failed", err.Error())
		return
	}
	m.ID = types.StringValue(stID)
	m.SlotTypeID = types.StringValue(stID)
	m.Description = dsString(res.Body, "description")
	m.Sensitive = dsBool(res.Body, "sensitive")
	m.MainLanguageCode = dsString(res.Body, "mainLanguageCode")
	// Empty, non-nil so an unexpectedly value-less slot type yields [] rather than
	// null (a null list errors on iteration in a config).
	m.Values = []slotTypeDSValueModel{}
	if vals, ok := res.Body["values"].([]any); ok {
		for _, it := range vals {
			vm, ok := it.(map[string]any)
			if !ok {
				continue
			}
			syns := []string{}
			if raw, ok := vm["synonyms"].([]any); ok {
				for _, s := range raw {
					if str, ok := s.(string); ok {
						syns = append(syns, str)
					}
				}
			}
			m.Values = append(m.Values, slotTypeDSValueModel{
				Value:           dsString(vm, "value"),
				ValueID:         dsString(vm, "valueId"),
				Synonyms:        dsStringList(ctx, syns),
				SkipTraining:    refreshKeyedBool(types.BoolNull(), vm["skipTraining"]),
				SkipTranslation: refreshKeyedBool(types.BoolNull(), vm["skipTranslation"]),
				ChoicePayload:   refreshKeyedString(types.StringNull(), vm["choicePayload"]),
			})
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
