// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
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

// translationResource manages the translated content of ONE translatable resource in ONE language:
// GetResourceTranslations / PutResourceTranslations in translations.smithy.
//
// WHAT THE SERVICE DOES, measured live on 2026-12-18 (design: provider issue #3). Each point is a
// decision below.
//   - PUT REPLACES the whole map for that (resource, language). So one Terraform resource owns the
//     pair, and a plan diff is exactly what the next PUT sends.
//   - PUT with an empty map clears it. That is Delete.
//   - PUT for the resource's MAIN language returns SUCCEEDED and changes nothing: the main language's
//     text is the resource's own. Accepting that config would show a diff on every plan, so Create and
//     Update refuse it.
//   - Node, message, value, step and article ids are NOT validated: translations for ids the resource
//     does not have are stored. Create and Update warn about them, since they usually mean the
//     resource was edited and the translation was not.
//   - A language the workspace has not enabled is accepted. The AWS docs say to enable it first, so
//     that is a warning, not an error.
//   - Translations do NOT survive their resource being replaced (same id, fresh record). Read then
//     sees them gone and the next apply restores them; the documented replace_triggered_by makes it
//     happen in the same apply.
//
// Translations ship in an application BUILD (AWS docs: "create a new application build so the latest
// language content is included"), so the example feeds translations_json into the build's
// content_hash.
type translationResource struct{ c *client.Client }

func NewTranslationResource() resource.Resource { return &translationResource{} }

// translatableResourceTypes is the TranslatableResourceType enum. `journey` is a Live Sync script
// (verified live: the identifier is the script's id and Get returns its steps).
var translatableResourceTypes = []string{"flow", "slotType", "journey", "knowledgeBase"}

type translationModel struct {
	ID                 types.String `tfsdk:"id"`
	WorkspaceID        types.String `tfsdk:"workspace_id"`
	ResourceType       types.String `tfsdk:"resource_type"`
	ResourceIdentifier types.String `tfsdk:"resource_identifier"`
	LanguageCode       types.String `tfsdk:"language_code"`
	TranslationsJSON   types.String `tfsdk:"translations_json"`
}

func (r *translationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_translation"
}

func (r *translationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "The translated content of one resource in one language: a flow's messages, a slot type's " +
			"values and synonyms, a Live Sync script's steps, or a Q&A knowledge base's articles. This resource owns " +
			"the whole translation for that resource and language, because the service replaces it on every write.\n\n" +
			"Translations reach customers only through a new **application build**, so include `translations_json` " +
			"in the build's `content_hash`. A translation is lost when its resource is **replaced**, so add " +
			"`lifecycle { replace_triggered_by = [<that resource>] }`. Enable the language on the workspace first " +
			"(`acxd_workspace_languages`); the service accepts a translation without it, and this resource warns.\n\n" +
			"**Which language a conversation uses** is the Amazon Connect contact's language, set in the contact flow " +
			"before the agentic CX designer block (the **Set voice** block's language, `UpdateContactData` " +
			"`LanguageCode` in flow JSON). With no translation for that language, the conversation uses the resource's " +
			"main-language text. The application's `settings.language_codes` and the deployment's `language_codes` " +
			"must include the language; the workspace's languages do not change what a deployed application serves " +
			"(verified end to end through Amazon Connect, December 2026).\n\n" +
			"~> **Slot types need a main language.** The service fails every translation write for a slot type stored " +
			"without one, with `500 Failed to update translations.` `acxd_slot_type` sets `main_language_code` to `en-US` " +
			"on create unless configured. A slot type created through the API without one, including by this provider " +
			"before 1.5.0, needs `main_language_code` set first, which updates it in place. This resource checks before it " +
			"writes and says so.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "`<resource_type>/<resource_identifier>/<language_code>`, also the import id.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"resource_type": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "`flow`, `slotType`, `journey` (a Live Sync script) or `knowledgeBase` (articles). " +
					"Changing it replaces the translation.",
				Validators:    []validator.String{stringOneOf(translatableResourceTypes...)},
				PlanModifiers: replace,
			},
			"resource_identifier": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "The translated resource's id: `acxd_flow.flow_id`, `acxd_slot_type.slot_type_id`, " +
					"`acxd_live_sync_script.id` or `acxd_knowledge_base.id`. Changing it replaces the translation.",
				Validators:    []validator.String{stringMaxLen(256)},
				PlanModifiers: replace,
			},
			"language_code": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "Target language. Not the resource's main language, whose text is the resource's own: " +
					"the service ignores a translation for it, so it is refused. Changing it replaces the translation.",
				Validators:    []validator.String{stringOneOf(sdkLanguageCodes...)},
				PlanModifiers: replace,
			},
			"translations_json": schema.StringAttribute{
				Required: true,
				MarkdownDescription: "The translation as JSON, in the shape of the service's `ResourceTranslations` " +
					"member for `resource_type`:\n\n" +
					"- `flow`: an object of node id → message id → `{ \"text\": \"…\" }`.\n" +
					"- `slotType`: a list of `{ \"valueId\": \"…\", \"value\": \"…\", \"synonyms\": [\"…\"] }`.\n" +
					"- `journey`: a list of `{ \"stepId\": \"…\", \"body\": \"…\" }`.\n" +
					"- `knowledgeBase`: a list of `{ \"articleId\": \"…\", \"question\": { \"text\": \"…\" }, " +
					"\"responses\": [{ \"type\": \"text\", \"body\": \"…\" }] }`.\n\n" +
					"`skipTranslation` and `translated` are optional and default to `false`. Order and formatting do not " +
					"matter: the plan compares meaning, not text.",
			},
		},
	}
}

func (r *translationResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// ValidateConfig checks the JSON's top-level shape for the resource type at plan time, when both are
// known. The deeper fields are the service's to judge.
func (r *translationResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var rt, tj types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("resource_type"), &rt)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("translations_json"), &tj)...)
	if resp.Diagnostics.HasError() || anyUnknown(rt, tj) || rt.IsNull() || tj.IsNull() {
		return
	}
	if _, err := parseTranslations(rt.ValueString(), tj.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("translations_json"), "Invalid translations_json", err.Error())
	}
}

// parseTranslations decodes translations_json and checks its top-level shape: an object for flow, a
// list of objects for the others.
func parseTranslations(resourceType, raw string) (any, error) {
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return nil, fmt.Errorf("not valid JSON: %w", err)
	}
	switch resourceType {
	case "flow":
		obj, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("a flow translation is an object of node id → message id → {\"text\": …}")
		}
		for node, msgs := range obj {
			m, ok := msgs.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("node %q: expected an object of message id → {\"text\": …}", node)
			}
			for id, msg := range m {
				if _, ok := msg.(map[string]any); !ok {
					return nil, fmt.Errorf("node %q message %q: expected an object with \"text\"", node, id)
				}
			}
		}
	default:
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("a %s translation is a JSON list of objects", resourceType)
		}
		for i, item := range list {
			if _, ok := item.(map[string]any); !ok {
				return nil, fmt.Errorf("item %d: expected an object", i)
			}
		}
	}
	return v, nil
}

// canonicalTranslations is the form two translations are compared in: the service's defaults filled
// in, lists sorted by their id, and JSON keys sorted (encoding/json sorts map keys). Equal canonical
// forms mean the same translation, whatever the order or formatting of what was written.
func canonicalTranslations(resourceType string, v any) string {
	withFlags := func(o map[string]any, flags ...string) map[string]any {
		out := make(map[string]any, len(o)+len(flags))
		for k, x := range o {
			out[k] = x
		}
		for _, f := range flags {
			if _, ok := out[f]; !ok {
				out[f] = false
			}
		}
		return out
	}
	sortByKey := func(list []any, key string) []any {
		out := append([]any(nil), list...)
		sort.SliceStable(out, func(i, j int) bool {
			a, _ := out[i].(map[string]any)
			b, _ := out[j].(map[string]any)
			return fmt.Sprint(a[key]) < fmt.Sprint(b[key])
		})
		return out
	}
	var norm any
	switch resourceType {
	case "flow":
		nodes, _ := v.(map[string]any)
		out := map[string]any{}
		for node, msgs := range nodes {
			mm, _ := msgs.(map[string]any)
			outMsgs := map[string]any{}
			for id, msg := range mm {
				o, _ := msg.(map[string]any)
				outMsgs[id] = withFlags(o, "skipTranslation", "translated")
			}
			out[node] = outMsgs
		}
		norm = out
	case "slotType":
		list, _ := v.([]any)
		var out []any
		for _, item := range list {
			o := withFlags(item.(map[string]any), "skipTranslation", "translated")
			if syn, ok := o["synonyms"].([]any); ok {
				s := append([]any(nil), syn...)
				sort.SliceStable(s, func(i, j int) bool { return fmt.Sprint(s[i]) < fmt.Sprint(s[j]) })
				o["synonyms"] = s
			}
			out = append(out, o)
		}
		norm = sortByKey(out, "valueId")
	case "journey":
		list, _ := v.([]any)
		var out []any
		for _, item := range list {
			out = append(out, withFlags(item.(map[string]any), "translated"))
		}
		norm = sortByKey(out, "stepId")
	default: // knowledgeBase: each article also comes back with both flags (verified live)
		list, _ := v.([]any)
		var out []any
		for _, item := range list {
			out = append(out, withFlags(item.(map[string]any), "skipTranslation", "translated"))
		}
		norm = sortByKey(out, "articleId")
	}
	if norm == nil {
		if resourceType == "flow" {
			norm = map[string]any{}
		} else {
			norm = []any{}
		}
	}
	b, _ := json.Marshal(norm)
	return string(b)
}

// emptyTranslations is what clears a translation: the type's empty member.
func emptyTranslations(resourceType string) any {
	if resourceType == "flow" {
		return map[string]any{}
	}
	return []any{}
}

func (m *translationModel) query(language string) string {
	return "/sdk/translations?" + url.Values{
		"resourceType":       {m.ResourceType.ValueString()},
		"resourceIdentifier": {m.ResourceIdentifier.ValueString()},
		"languageCode":       {language},
	}.Encode()
}

func (m *translationModel) put(ctx context.Context, c *client.Client, content any) error {
	res, err := c.Do(ctx, "PUT", "/sdk/translations", map[string]any{
		"resourceType":       m.ResourceType.ValueString(),
		"resourceIdentifier": m.ResourceIdentifier.ValueString(),
		"languageCode":       m.LanguageCode.ValueString(),
		"translations":       map[string]any{m.ResourceType.ValueString(): content},
	})
	if err != nil {
		return err
	}
	if st, _ := res.Body["status"].(string); st != "" && st != "SUCCEEDED" {
		return fmt.Errorf("PutResourceTranslations returned status %q", st)
	}
	return nil
}

// targetPath is the translated resource's own GET route, used for its main language.
func (m *translationModel) targetPath() string {
	id := url.PathEscape(m.ResourceIdentifier.ValueString())
	switch m.ResourceType.ValueString() {
	case "flow":
		return "/sdk/flows/" + id
	case "journey":
		return "/sdk/live-sync-scripts/" + id
	case "knowledgeBase":
		return "/sdk/knowledge-bases/" + id
	default:
		return "/sdk/slot-types/" + id
	}
}

// translationIDs returns the ids a translation of this type addresses: node/message pairs for a flow,
// valueId / stepId / articleId for the others.
func translationIDs(resourceType string, v any) []string {
	var ids []string
	switch resourceType {
	case "flow":
		nodes, _ := v.(map[string]any)
		for node, msgs := range nodes {
			mm, _ := msgs.(map[string]any)
			for id := range mm {
				ids = append(ids, node+"/"+id)
			}
		}
	default:
		key := map[string]string{"slotType": "valueId", "journey": "stepId", "knowledgeBase": "articleId"}[resourceType]
		list, _ := v.([]any)
		for _, item := range list {
			if o, ok := item.(map[string]any); ok {
				if id, ok := o[key].(string); ok && id != "" {
					ids = append(ids, id)
				}
			}
		}
	}
	sort.Strings(ids)
	return ids
}

// preflight runs before every write. It refuses a translation of the resource's main language and
// warns about ids the resource does not have and a language the workspace has not enabled. Only the
// first is an error, because only it can never converge.
func (r *translationResource) preflight(ctx context.Context, c *client.Client, m *translationModel, content any, diags *diag.Diagnostics) {
	lang := m.LanguageCode.ValueString()
	res, err := c.Do(ctx, "GET", m.targetPath(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			diags.AddAttributeError(path.Root("resource_identifier"), "Translated resource not found",
				fmt.Sprintf("No %s %q exists in this workspace, so there is nothing to translate.", m.ResourceType.ValueString(), m.ResourceIdentifier.ValueString()))
		} else {
			diags.AddError("Could not read the translated resource", err.Error())
		}
		return
	}
	main, _ := res.Body["mainLanguageCode"].(string)
	if main != "" && main == lang {
		diags.AddAttributeError(path.Root("language_code"), "language_code is the resource's main language",
			fmt.Sprintf("%s %q is written in %s, so its %s text is its own. The service accepts a translation for "+
				"it and ignores it, so this resource would show a diff on every plan. Translate into another language, "+
				"or change the text on the resource itself.", m.ResourceType.ValueString(), m.ResourceIdentifier.ValueString(), main, main))
		return
	}

	// A SLOT TYPE WITHOUT A MAIN LANGUAGE CANNOT BE TRANSLATED. The service fails every translation
	// write for one with 500 "Failed to update translations." (measured 2026-12-18; setting a main
	// language fixes it, measured 2026-12-20). Refuse here with the fix rather than send a write that
	// can only fail.
	if m.ResourceType.ValueString() == "slotType" && main == "" {
		diags.AddAttributeError(path.Root("resource_identifier"), "Slot type has no main language",
			fmt.Sprintf("Slot type %q was stored without a main language, and the service fails every translation "+
				"write for such a slot type with `500 Failed to update translations.` Set `main_language_code` on its "+
				"`acxd_slot_type`, for example `main_language_code = \"en-US\"`. That updates the slot type in place, "+
				"and this translation can then be written in the same apply.", m.ResourceIdentifier.ValueString()))
		return
	}

	// Ids the resource has: its own text, read back in the main language. A slot type's value ids
	// come from the slot type itself.
	known := map[string]bool{}
	if m.ResourceType.ValueString() == "slotType" {
		vals, _ := res.Body["values"].([]any)
		for _, x := range vals {
			if o, ok := x.(map[string]any); ok {
				if id, ok := o["valueId"].(string); ok {
					known[id] = true
				}
			}
		}
	} else if main != "" {
		if src, err := c.Do(ctx, "GET", m.query(main), nil); err == nil {
			if t, ok := src.Body["translations"].(map[string]any); ok {
				for _, id := range translationIDs(m.ResourceType.ValueString(), t[m.ResourceType.ValueString()]) {
					known[id] = true
				}
			}
		}
	}
	if len(known) > 0 {
		var unknown []string
		for _, id := range translationIDs(m.ResourceType.ValueString(), content) {
			if !known[id] {
				unknown = append(unknown, id)
			}
		}
		if len(unknown) > 0 {
			diags.AddAttributeWarning(path.Root("translations_json"), "Translation names ids the resource does not have",
				fmt.Sprintf("%s %q has no %s. The service stores the translation anyway, but nothing uses it. This "+
					"usually means the resource changed and the translation did not.", m.ResourceType.ValueString(),
					m.ResourceIdentifier.ValueString(), strings.Join(unknown, ", ")))
		}
	}

	if lr, err := c.Do(ctx, "GET", "/sdk/languages", nil); err == nil {
		enabled := false
		codes, _ := lr.Body["languageCodes"].([]any)
		for _, x := range codes {
			if x == lang {
				enabled = true
			}
		}
		if !enabled {
			diags.AddAttributeWarning(path.Root("language_code"), "Language not enabled in the workspace",
				fmt.Sprintf("%s is not in this workspace's languages. The service accepts the translation, but the AWS "+
					"documentation says to add the language to the workspace first (acxd_workspace_languages).", lang))
		}
	}
}

func (r *translationResource) write(ctx context.Context, m *translationModel, diags *diag.Diagnostics, what string) {
	c := scopedClient(r.c, m.WorkspaceID)
	content, err := parseTranslations(m.ResourceType.ValueString(), m.TranslationsJSON.ValueString())
	if err != nil {
		diags.AddAttributeError(path.Root("translations_json"), "Invalid translations_json", err.Error())
		return
	}
	r.preflight(ctx, c, m, content, diags)
	if diags.HasError() {
		return
	}
	if err := m.put(ctx, c, content); err != nil {
		detail := err.Error()
		// The known cause of a slot type 500, a missing main language, is refused by preflight. A 500 that
		// gets here has another cause, so say what was ruled out rather than guess.
		if m.ResourceType.ValueString() == "slotType" && strings.Contains(detail, "500") {
			detail += "\n\nThe slot type has a main language, so this is not the known cause of this error (a slot type " +
				"stored without one). Check that every `valueId` in the translation exists on the slot type."
		}
		diags.AddError(what+" translation failed", detail)
		return
	}
	m.ID = types.StringValue(m.ResourceType.ValueString() + "/" + m.ResourceIdentifier.ValueString() + "/" + m.LanguageCode.ValueString())
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
}

func (r *translationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m translationModel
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

func (r *translationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m translationModel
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

func (r *translationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m translationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", m.query(m.LanguageCode.ValueString()), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			// The translated resource is gone, and its translations with it.
			resp.State.RemoveResource(ctx)
			return
		}
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "translation "+m.ID.ValueString(), err)
			return
		}
		resp.Diagnostics.AddWarning("Could not verify translation "+m.ID.ValueString(),
			fmt.Sprintf("Leaving state as-is rather than assuming it changed: %v", err))
		return
	}
	t, _ := res.Body["translations"].(map[string]any)
	server := t[m.ResourceType.ValueString()]
	// Keep what was written when it means the same thing, so formatting and order never show as a
	// diff. Anything else, including translations lost when their resource was replaced, becomes the
	// server's value, and the plan puts the configured one back.
	if prior, perr := parseTranslations(m.ResourceType.ValueString(), m.TranslationsJSON.ValueString()); perr != nil ||
		canonicalTranslations(m.ResourceType.ValueString(), prior) != canonicalTranslations(m.ResourceType.ValueString(), server) {
		if server == nil {
			server = emptyTranslations(m.ResourceType.ValueString())
		}
		b, _ := json.Marshal(server)
		m.TranslationsJSON = types.StringValue(string(b))
	}
	m.ID = types.StringValue(m.ResourceType.ValueString() + "/" + m.ResourceIdentifier.ValueString() + "/" + m.LanguageCode.ValueString())
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *translationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m translationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	// Deleting a translation is writing an empty one (verified live: the map reads back empty). A
	// resource that is already gone took its translations with it.
	if err := m.put(ctx, c, emptyTranslations(m.ResourceType.ValueString())); err != nil {
		if res, _ := c.Do(ctx, "GET", m.targetPath(), nil); res != nil && res.Status == 404 {
			return
		}
		resp.Diagnostics.AddError("Delete translation failed", err.Error())
	}
}

// ImportState takes `<resource_type>/<resource_identifier>/<language_code>`. The identifier is
// everything between the first and the last slash, so an identifier with a slash still imports.
func (r *translationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	first, last := strings.Index(req.ID, "/"), strings.LastIndex(req.ID, "/")
	if first <= 0 || last <= first+1 || last == len(req.ID)-1 {
		resp.Diagnostics.AddError("Invalid import id",
			"Expected <resource_type>/<resource_identifier>/<language_code>, for example flow/greetingFlow/es-US.")
		return
	}
	rt, ident, lang := req.ID[:first], req.ID[first+1:last], req.ID[last+1:]
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("resource_type"), rt)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("resource_identifier"), ident)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("language_code"), lang)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	// Read fills translations_json from the service; an empty placeholder makes it differ from
	// anything real.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("translations_json"), "")...)
}
