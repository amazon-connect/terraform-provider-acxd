// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// workspaceLanguagesResource manages a workspace's language list: GetWorkspaceLanguages and
// UpdateWorkspaceLanguages in languages.smithy. A singleton per workspace.
//
// WHAT THE SERVICE DOES, measured live on 2026-12-18 (design: provider issue #3):
//   - A new workspace has ["en-US"]. PUT replaces the list, and an empty list is a 400. So there is
//     nothing to delete: Delete leaves the list as it is and only stops managing it.
//   - PUT accepts a list WITHOUT the main language of the workspace's resources. That is legal but
//     almost certainly a mistake, so Create and Update warn about it.
//   - PropagateWorkspaceLanguages is NOT called. It rewrites `language_codes` on every flow, Live Sync
//     script and knowledge base to this list, which shows as drift on every one Terraform manages.
//     With Terraform, set `language_codes` on each resource; this list is what the workspace offers.
//     (coverage.yaml: excluded, kind: command.)
type workspaceLanguagesResource struct{ c *client.Client }

func NewWorkspaceLanguagesResource() resource.Resource { return &workspaceLanguagesResource{} }

type workspaceLanguagesModel struct {
	ID            types.String `tfsdk:"id"`
	WorkspaceID   types.String `tfsdk:"workspace_id"`
	LanguageCodes types.Set    `tfsdk:"language_codes"`
}

func (r *workspaceLanguagesResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_languages"
}

func (r *workspaceLanguagesResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The languages a workspace supports, as the console's **Translations → Languages** tab sets " +
			"them. One per workspace.\n\n" +
			"Destroying it does not remove languages: a workspace must keep at least one, so destroy only stops " +
			"managing the list. This resource never runs the console's **Apply languages**, which rewrites every " +
			"flow's, Live Sync script's and knowledge base's `language_codes` to this list and would show as drift on " +
			"each one Terraform manages. Set `language_codes` on those resources instead.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The workspace id, also the import id.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"language_codes": schema.SetAttribute{
				Required:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "The workspace's languages, at least one. Include the main language of its resources.",
				Validators:          []validator.Set{workspaceLanguageSet{}},
			},
		},
	}
}

func (r *workspaceLanguagesResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

func (m *workspaceLanguagesModel) codes(ctx context.Context, diags *diag.Diagnostics) []string {
	var out []string
	diags.Append(m.LanguageCodes.ElementsAs(ctx, &out, false)...)
	sort.Strings(out)
	return out
}

// mainLanguageWarnings names the resources whose main language the list leaves out. Best-effort: a
// failed list only skips the check.
func mainLanguageWarnings(ctx context.Context, c *client.Client, codes []string, diags *diag.Diagnostics) {
	have := map[string]bool{}
	for _, l := range codes {
		have[l] = true
	}
	missing := map[string][]string{}
	for _, src := range []struct{ path, label, idKey string }{
		{"/sdk/flows", "flow", "flowId"},
		{"/sdk/live-sync-scripts", "Live Sync script", "name"},
		{"/sdk/knowledge-bases", "knowledge base", "name"},
	} {
		res, err := c.Do(ctx, "GET", src.path, nil)
		if err != nil {
			continue
		}
		items, _ := res.Body["items"].([]any)
		for _, it := range items {
			o, _ := it.(map[string]any)
			lang, _ := o["mainLanguageCode"].(string)
			if lang != "" && !have[lang] {
				missing[lang] = append(missing[lang], fmt.Sprintf("%s %v", src.label, o[src.idKey]))
			}
		}
	}
	langs := make([]string, 0, len(missing))
	for l := range missing {
		langs = append(langs, l)
	}
	sort.Strings(langs)
	for _, l := range langs {
		names := missing[l]
		more := ""
		if len(names) > 5 {
			more = fmt.Sprintf(" and %d more", len(names)-5)
			names = names[:5]
		}
		diags.AddAttributeWarning(path.Root("language_codes"), "Workspace languages leave out a main language",
			fmt.Sprintf("%s is the main language of %s%s, but it is not in language_codes. The service accepts the "+
				"list; add %s unless those resources are moving to another language.", l, strings.Join(names, ", "), more, l))
	}
}

func (r *workspaceLanguagesResource) write(ctx context.Context, m *workspaceLanguagesModel, diags *diag.Diagnostics, what string) {
	c := scopedClient(r.c, m.WorkspaceID)
	codes := m.codes(ctx, diags)
	if diags.HasError() {
		return
	}
	mainLanguageWarnings(ctx, c, codes, diags)
	if _, err := c.Do(ctx, "PUT", "/sdk/languages", map[string]any{"languageCodes": codes}); err != nil {
		diags.AddError(what+" workspace_languages failed", err.Error())
		return
	}
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	m.ID = m.WorkspaceID
}

func (r *workspaceLanguagesResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m workspaceLanguagesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &m, &resp.Diagnostics, "Create")
	if resp.Diagnostics.HasError() {
		return
	}
	m.WorkspaceID = resolveWorkspaceID(scopedClient(r.c, m.WorkspaceID), m.WorkspaceID) // write resolved it; idempotent
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *workspaceLanguagesResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m workspaceLanguagesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.write(ctx, &m, &resp.Diagnostics, "Update")
	if resp.Diagnostics.HasError() {
		return
	}
	m.WorkspaceID = resolveWorkspaceID(scopedClient(r.c, m.WorkspaceID), m.WorkspaceID) // write resolved it; idempotent
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *workspaceLanguagesResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m workspaceLanguagesModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/languages", nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx) // the workspace itself is gone
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "workspace_languages "+m.ID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddWarning("Could not verify workspace languages "+m.ID.ValueString(),
			fmt.Sprintf("Leaving state as-is rather than assuming they changed: %v", err))
		return
	}
	raw, _ := res.Body["languageCodes"].([]any)
	codes := make([]string, 0, len(raw))
	for _, x := range raw {
		if s, ok := x.(string); ok {
			codes = append(codes, s)
		}
	}
	set, d := types.SetValueFrom(ctx, types.StringType, codes)
	resp.Diagnostics.Append(d...)
	m.LanguageCodes = set
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	m.ID = m.WorkspaceID
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// Delete stops managing the list and leaves it as it is: a workspace must keep at least one language,
// and there is no state to return it to.
func (r *workspaceLanguagesResource) Delete(_ context.Context, _ resource.DeleteRequest, resp *resource.DeleteResponse) {
	resp.Diagnostics.AddWarning("Workspace languages left as they are",
		"A workspace always has at least one language, so destroying acxd_workspace_languages only stops "+
			"Terraform from managing the list. The languages stay enabled.")
}

func (r *workspaceLanguagesResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
}

// workspaceLanguageSet requires at least one language, each a LanguageCode member, so both mistakes
// fail at plan time instead of as a 400 at apply.
type workspaceLanguageSet struct{}

func (workspaceLanguageSet) Description(context.Context) string {
	return "at least one LanguageCode enum member, e.g. en-US, es-US, fr-CA"
}
func (v workspaceLanguageSet) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}
func (workspaceLanguageSet) ValidateSet(_ context.Context, req validator.SetRequest, resp *validator.SetResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	els := req.ConfigValue.Elements()
	if len(els) == 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "No languages",
			"A workspace must keep at least one language: the service rejects an empty list.")
		return
	}
	for _, el := range els {
		s, ok := el.(types.String)
		if !ok || s.IsNull() || s.IsUnknown() || slices.Contains(sdkLanguageCodes, s.ValueString()) {
			continue
		}
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid language code",
			fmt.Sprintf("%q is not a LanguageCode member. Codes are case-sensitive and hyphenated, "+
				"e.g. en-US, es-US, fr-CA, pt-BR.", s.ValueString()))
	}
}
