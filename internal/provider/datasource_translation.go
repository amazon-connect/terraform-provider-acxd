// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// translationDataSource reads one resource's translation in one language (GetResourceTranslations)
// without owning it. Two uses: reading translations someone maintains in the console, and reading
// the resource's MAIN language, which returns the resource's own text with every node, message,
// value, step or article id. That second one is the easiest way to get the ids acxd_translation
// needs. A language with no translation reads as an empty map or list, not an error (verified live).
type translationDataSource struct{ c *client.Client }

// NewTranslationDataSource returns the data.acxd_translation factory.
func NewTranslationDataSource() datasource.DataSource { return &translationDataSource{} }

type translationDataSourceModel struct {
	WorkspaceID        types.String `tfsdk:"workspace_id"`
	ID                 types.String `tfsdk:"id"`
	ResourceType       types.String `tfsdk:"resource_type"`
	ResourceIdentifier types.String `tfsdk:"resource_identifier"`
	LanguageCode       types.String `tfsdk:"language_code"`
	TranslationsJSON   types.String `tfsdk:"translations_json"`
}

func (d *translationDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_translation"
}

func (d *translationDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads one resource's translation in one language without managing it.\n\n" +
			"Read the resource's **main language** to get its own text, with every node, message, value, step or article " +
			"id: those are the ids `acxd_translation`'s `translations_json` uses. A language with no translation reads as " +
			"an empty object (`flow`) or list (the others), not an error.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDDataSourceAttribute(),
			"id": schema.StringAttribute{Computed: true,
				MarkdownDescription: "`<resource_type>/<resource_identifier>/<language_code>`."},
			"resource_type": schema.StringAttribute{Required: true,
				MarkdownDescription: "`flow`, `slotType`, `journey` (a Live Sync script) or `knowledgeBase` (articles).",
				Validators:          []validator.String{stringOneOf(translatableResourceTypes...)}},
			"resource_identifier": schema.StringAttribute{Required: true,
				MarkdownDescription: "The resource's id: a flow id, a slot type id, a Live Sync script id or a knowledge base id."},
			"language_code": schema.StringAttribute{Required: true,
				MarkdownDescription: "Language to read. The resource's main language returns its own text.",
				Validators:          []validator.String{stringOneOf(sdkLanguageCodes...)}},
			"translations_json": schema.StringAttribute{Computed: true,
				MarkdownDescription: "The translation as JSON, in the same shape `acxd_translation` takes, including the " +
					"`skipTranslation` and `translated` flags the service returns. Decode it with `jsondecode`."},
		},
	}
}

func (d *translationDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if c := dsConfigureClient(req, resp); c != nil {
		d.c = c
	}
}

func (d *translationDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m translationDataSourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(d.c, m.WorkspaceID)
	tm := translationModel{ResourceType: m.ResourceType, ResourceIdentifier: m.ResourceIdentifier, LanguageCode: m.LanguageCode}
	res, err := c.Do(ctx, "GET", tm.query(m.LanguageCode.ValueString()), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.Diagnostics.AddError("Translated resource not found",
				fmt.Sprintf("No %s %q exists in this workspace.", m.ResourceType.ValueString(), m.ResourceIdentifier.ValueString()))
			return
		}
		resp.Diagnostics.AddError("Read translation failed", err.Error())
		return
	}
	t, _ := res.Body["translations"].(map[string]any)
	v := t[m.ResourceType.ValueString()]
	// A RESOURCE'S OWN TEXT APPEARS A MOMENT AFTER IT IS WRITTEN. Measured live (2026-12-18): right
	// after a flow is created, reading it in its main language sometimes returns an empty map, and the
	// text appears within about 1.5 seconds. A configuration that creates a flow and reads it in the
	// same apply hit exactly that. So an empty answer for the resource's MAIN language is retried
	// briefly; any other language is not, because an empty translation is an ordinary answer there.
	if translationIsEmpty(v) && d.isMainLanguage(ctx, c, &tm) {
		for _, steps := range []int{1, 2, 3, 4} { // about 10 seconds in total
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(steps) * translationRetryUnit):
			}
			if r2, err := c.Do(ctx, "GET", tm.query(m.LanguageCode.ValueString()), nil); err == nil {
				t2, _ := r2.Body["translations"].(map[string]any)
				if v2 := t2[m.ResourceType.ValueString()]; !translationIsEmpty(v2) {
					v = v2
					break
				}
			}
		}
	}
	if v == nil {
		v = emptyTranslations(m.ResourceType.ValueString())
	}
	b, _ := json.Marshal(v)
	m.TranslationsJSON = types.StringValue(string(b))
	m.ID = types.StringValue(m.ResourceType.ValueString() + "/" + m.ResourceIdentifier.ValueString() + "/" + m.LanguageCode.ValueString())
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// translationRetryUnit is the base of the main-language retry waits (1, 2, 3 and 4 units); tests shrink it.
var translationRetryUnit = time.Second

func translationIsEmpty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case map[string]any:
		return len(x) == 0
	case []any:
		return len(x) == 0
	}
	return false
}

// isMainLanguage reports whether the read is in the resource's main language. Slot types have none.
func (d *translationDataSource) isMainLanguage(ctx context.Context, c *client.Client, tm *translationModel) bool {
	if tm.ResourceType.ValueString() == "slotType" {
		return false
	}
	res, err := c.Do(ctx, "GET", tm.targetPath(), nil)
	if err != nil || res == nil {
		return false
	}
	main, _ := res.Body["mainLanguageCode"].(string)
	return main != "" && main == tm.LanguageCode.ValueString()
}
