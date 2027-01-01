// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// applicationResource manages an ACXD application: the top-level object that
// attaches flows and sets default flows.
//
// settings_json is passed through as an opaque JSON object so the PoC covers the
// full settings surface (defaultFlows, languageCodes, guardrails, clusters, …)
// without modeling every field yet — the launch version splits these into typed
// attributes. defaultFlows KB references by name are resolved to ids on write.
type applicationResource struct {
	c *client.Client
}

func NewApplicationResource() resource.Resource { return &applicationResource{} }

type applicationModel struct {
	ID          types.String   `tfsdk:"id"`
	WorkspaceID types.String   `tfsdk:"workspace_id"`
	Name        types.String   `tfsdk:"name"`
	Description types.String   `tfsdk:"description"`
	FlowIDs     []types.String `tfsdk:"flow_ids"`

	// Two front doors onto the same request field. `settings` is the typed form and
	// the documented default; `settings_json` is the original blob, kept working and
	// deprecated. Exactly
	// one must be set — enforced in ValidateConfig, since ConflictsWith alone cannot
	// express "at least one".
	Settings     *applicationSettingsModel `tfsdk:"settings"`
	SettingsJSON types.String              `tfsdk:"settings_json"`
}

func (r *applicationResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_application"
}

func (r *applicationResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An ACXD conversational application. Attaches flows and sets default flows.",
		Attributes: map[string]schema.Attribute{
			"workspace_id": workspaceIDAttribute(),
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "Server-assigned application id (UUID).",
				// The id never changes in place. Without UseStateForUnknown the framework plans it as
				// "known after apply" on ANY update (a new description, a settings change), and every
				// acxd_application_build and acxd_application_deployment that references it has
				// application_id RequiresReplace, so an ordinary application edit replaced the
				// application's builds and deployments. Every other resource's id already had this.
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{Required: true, MarkdownDescription: "Application name."},
			"description": schema.StringAttribute{
				Optional: true,
				// ASCII-only is a live finding, not a model constraint: the SDK rejects a
				// non-ASCII description outright, and an em dash pasted from a design doc is
				// the usual way to hit it.
				MarkdownDescription: "Human description, max 200 characters. **ASCII only** — the service rejects non-ASCII here, so no em dashes, curly quotes or accents.",
			},
			"flow_ids": schema.ListAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Flow ids attached to this application (e.g. `[acxd_flow.auth.id, …]`).",
			},
			"settings": applicationSettingsSchema(),
			"settings_json": schema.StringAttribute{
				// Optional (was Required) now that `settings` is the typed alternative.
				// Widening Required -> Optional is safe for existing state: configs that
				// set it keep working unchanged.
				Optional:            true,
				DeprecationMessage:  "Use the typed `settings` block instead. `settings_json` still works and will be removed in the next major version.",
				MarkdownDescription: "**Deprecated** — use the typed `settings` block. Application settings as raw JSON (`languageCodes`, `defaultFlows`, `guardrails`, …); the server fills defaults for omitted keys. Refreshed on read for the keys you declare, so console edits show up in `terraform plan`.",
				// Read hydrates this, and the SDK re-serializes settings with its own key
				// ordering — without semantic comparison every refresh would leave a
				// byte-only diff that no apply can settle.
				PlanModifiers: []planmodifier.String{jsonSemanticEquality{}},
			},
		},
	}
}

// settingsFrontDoorError implements the ConflictsWith/at-least-one rule for the
// `settings` (typed) and `settings_json` (deprecated) pair. Returns nil when exactly one
// is set.
//
// Shared by ValidateConfig (plan time, where the user can act on it) and settingsPayload
// (apply time, so no future caller can bypass the rule). Hand-written for the same reason
// as webhookFrontDoorError: the declarative ConflictsWith validator lives in
// terraform-plugin-framework-validators, which this provider does not depend on.
//
// The "neither" branch matters because `settings_json` used to be Required and `settings`
// is why it no longer is: without this, relaxing it would quietly allow an application
// with no settings, which the SDK rejects (settings is @required).
func settingsFrontDoorError(typedSet, jsonSet bool) error {
	switch {
	case typedSet && jsonSet:
		return fmt.Errorf("`settings` and `settings_json` are two front doors onto the same field: set exactly one, not both (prefer the typed `settings` block)")
	case !typedSet && !jsonSet:
		return fmt.Errorf("one of `settings` or `settings_json` must be set: the SDK requires settings on every application")
	}
	return nil
}

// ValidateConfig surfaces the front-door rule at plan time instead of mid-apply.
func (r *applicationResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	// `settings` as an object, not into *applicationSettingsModel: an object from a variable, a module
	// input or another resource is unknown during validate and plan, which a struct pointer cannot hold
	// ("Value Conversion Error").
	var settings types.Object
	var settingsJSON types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("settings"), &settings)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("settings_json"), &settingsJSON)...)
	if resp.Diagnostics.HasError() {
		return
	}
	// UNKNOWN COUNTS AS SET, and getting that wrong made the flagship example unusable.
	// `settings_json` is routinely a jsonencode(...) that interpolates another resource's id —
	// examples/full/main.tf puts `acxd_knowledge_base.kb.id` in `ACXD.Unknown.knowledgeBaseId`
	// — and such a value is UNKNOWN during the plan that creates the knowledge base. Treating
	// unknown as unset made this validator report "one of `settings` or `settings_json` must be
	// set" for a config that plainly sets it, and ValidateResourceConfig runs on plan as well as
	// validate, so `terraform plan` could not even be reached. An unknown value is a value the
	// user wrote; only null or "" is an absence.
	//
	// And unknown is not "set" either: it can still turn out null, as
	// `settings = x == null ? null : {...}` from a module input does during validate. So the
	// exactly-one rule is judged only when both are known (see anyUnknown); apply enforces it again.
	if !anyUnknown(settings, settingsJSON) {
		jsonSet := !settingsJSON.IsNull() && settingsJSON.ValueString() != ""
		if err := settingsFrontDoorError(!settings.IsNull(), jsonSet); err != nil {
			resp.Diagnostics.AddError("Invalid application settings", err.Error())
		}
	}
	if !settings.IsNull() && fullyKnown(ctx, settings) {
		var s applicationSettingsModel
		if diags := settings.As(ctx, &s, basetypes.ObjectAsOptions{}); !diags.HasError() {
			warnOnEmptyDefaultFlows(&s, &resp.Diagnostics)
		}
	}
}

// warnOnEmptyDefaultFlows catches the one mistake in this schema that is otherwise UNDETECTABLE
// and completely silent.
//
// `default_flows` is an object with named triggers (`welcome`, `fallback`, …) and the provider adds
// the stage's wire prefix itself. Write the WIRE keys instead — `"ACXD.Welcome" = { ... }`, which is
// what the raw `settings_json` form legitimately uses and what the console and Smithy model show —
// and Terraform's type conversion drops them as extra object attributes. It does not warn. It does
// not fail `terraform validate`. The provider never sees them: by the time Config.Get runs, the keys
// are gone and every trigger is null. The service then accepts an application with no default flows,
// nothing validates references (builds and deploys do not check), and the result is an application that never greets anybody.
//
// That is exactly what happened to examples/lifecycle, which configured two default flows, sent
// none, and still built and deployed clean. It was only caught by diffing a plan's rendered
// `default_flows` against what the config appeared to say.
//
// Since the dropped keys are invisible here, the only available signature is the CONSEQUENCE: a
// `default_flows` block that is present but has no trigger set. That is almost never deliberate —
// an empty block accomplishes nothing — so warning on it costs a false positive that is itself
// worth fixing.
func warnOnEmptyDefaultFlows(s *applicationSettingsModel, diags *diag.Diagnostics) {
	if s == nil || s.DefaultFlows == nil {
		return
	}
	d := s.DefaultFlows
	for _, set := range []bool{
		d.Welcome != nil, d.Fallback != nil, d.Unknown != nil, d.Escalation != nil,
		d.Frustration != nil, d.Help != nil, d.Repeat != nil, d.Resume != nil,
	} {
		if set {
			return
		}
	}
	diags.AddWarning(
		"settings.default_flows is set but binds no flow",
		"No trigger is configured, so the application will be created with NO default flows and "+
			"will not respond to a conversation opening.\n\n"+
			"The usual cause is using the WIRE key names. Terraform silently discards object "+
			"attributes it does not recognize, so `\"ACXD.Welcome\" = { ... }` disappears without any "+
			"error. Use the trigger names and let the provider add the prefix:\n\n"+
			"    default_flows = {\n"+
			"      welcome = { flow_id = acxd_flow.greet.flow_id }\n"+
			"      unknown = { flow_id = acxd_flow.kb.flow_id, knowledge_base_id = acxd_knowledge_base.kb.id }\n"+
			"    }\n\n"+
			"Valid triggers: welcome, fallback, unknown, escalation, frustration, help, repeat, "+
			"resume. The `ACXD.`/`NLX.` prefixes are correct only inside the raw `settings_json` "+
			"form, which passes through verbatim.")
}

func (r *applicationResource) Configure(_ context.Context, req resource.ConfigureRequest, _ *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	r.c = req.ProviderData.(*client.Client)
}

// body builds the request. stage matters because the typed `settings` form has to key
// defaultFlows "ACXD.*" /prod but "NLX.*" on beta (see application_settings.go —
// the service accepts an unknown key silently, so guessing wrong yields an application
// whose default flows never bind).
func (m *applicationModel) body() (map[string]any, error) {
	settings, err := settingsPayload(m.Settings, m.SettingsJSON)
	if err != nil {
		return nil, err
	}
	flows := make([]any, 0, len(m.FlowIDs))
	for _, f := range m.FlowIDs {
		flows = append(flows, map[string]any{"flowId": f.ValueString()})
	}
	out := map[string]any{
		"name":     m.Name.ValueString(),
		"settings": settings,
		"flows":    flows,
	}
	if m.Description.ValueString() != "" {
		out["description"] = m.Description.ValueString()
	}
	return out, nil
}

func (r *applicationResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m applicationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid application", err.Error())
		return
	}
	// The applications already named like this one, listed BEFORE the POST. See the 5xx note below:
	// names are not unique, so only an id that was not here before can be the one this POST made.
	name := m.Name.ValueString()
	before, berr := r.idsByName(ctx, c, name)
	res, err := c.Do(ctx, "POST", "/sdk/applications", body)
	var id string
	if err != nil {
		// KNOWN SDK BUG (the service): POST /sdk/applications frequently
		// CREATES the application but still returns HTTP 500 ("Failed to create
		// application."). Verified: after a 500, the named app is present in the
		// workspace (and naive retries pile up duplicate shells). So on a 5xx,
		// reconcile by listing applications again and adopting the one this POST
		// made, rather than failing the apply.
		//
		// It used to adopt the LAST application with the name, which could be one that already
		// existed, built in the console or by another configuration. Terraform would then manage
		// it, and a later destroy would delete it. Now it adopts only an id absent from the listing
		// taken before the POST, and only when exactly one appeared. Residual: another create of the
		// same name in the same moment, whose application appears while this one genuinely failed.
		detail := err.Error()
		if res != nil && res.Status >= 500 {
			adopted, why := r.adoptCreated(ctx, c, name, before, berr)
			if adopted != "" {
				tflog.Warn(ctx, "application create returned a server error, but the application exists; adopting it",
					map[string]any{"application_id": adopted, "status": res.Status})
				id = adopted
			}
			detail += why
		}
		if id == "" {
			resp.Diagnostics.AddError("Create application failed", detail)
			return
		}
	} else {
		id, _ = res.Body["applicationId"].(string)
	}
	if id == "" {
		resp.Diagnostics.AddError("Create application failed", "response had no applicationId")
		return
	}
	m.ID = types.StringValue(id)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	// State first, so that if the follow-up below fails the application is not orphaned:
	// Terraform taints a resource whose Create returned an error, and the next apply replaces it.
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
	warning, err := settleCreatedSettings(ctx, c, id, body)
	if err != nil {
		resp.Diagnostics.AddError("Create application: language codes did not take", err.Error())
	} else if warning != "" {
		resp.Diagnostics.AddWarning("Create application: language codes not confirmed", warning)
	}
}

// settleCreatedSettings re-sends the settings that CreateApplication does not apply.
//
// Measured against the service on 2026-11-23: POST /sdk/applications answers 201 and stores
// `languageCodes` as ["en-US"] whatever the request says (["es-US", "en-US"] included), while
// PATCH applies them and validates them (an unsupported code is a 400 naming the element). The
// typed `settings` block is config-authoritative and not refreshed on read, so without this an
// application declared with several languages was created English-only, and no later plan showed
// a diff that could fix it: only the "changed outside Terraform" warning, which was wrong about
// the cause.
//
// So: if languages are declared, read back what the service kept. Only when a declared language is
// missing (or the settings cannot be read) send exactly the PATCH an Update would, then require every
// declared language to be present. The trigger is deliberately narrow: languages are the only setting
// measured to be dropped, and widening it would add a write, and a new way for a create to fail, to
// applications that 1.0.0 created correctly.
func settleCreatedSettings(ctx context.Context, c *client.Client, id string, body map[string]any) (warning string, err error) {
	declared, err := jsonObject(body["settings"])
	if err != nil || len(declared) == 0 {
		return "", nil
	}
	if want, _ := declared["languageCodes"].([]any); len(want) == 0 {
		return "", nil
	}
	// A failed or empty read is not evidence the languages took; re-sending is safe because it is
	// Update's request.
	if server, err := applicationSettings(ctx, c, id); err == nil && server != nil &&
		len(missingLanguageCodes(declared, server)) == 0 {
		return "", nil
	}
	if err := patchApplication(ctx, c, id, body); err != nil {
		return "", fmt.Errorf("application %s was created, but applying its language codes failed: %w", id, err)
	}
	server, err := applicationSettings(ctx, c, id)
	if err != nil || server == nil {
		why := "the response carried no settings"
		if err != nil {
			why = err.Error()
		}
		return fmt.Sprintf("Application %s was created and its settings were re-sent, but reading them back "+
			"failed (%s), so the provider could not confirm that every configured language was kept. Check "+
			"the application's languages in the console.", id, why), nil
	}
	if missing := missingLanguageCodes(declared, server); len(missing) > 0 {
		return "", fmt.Errorf("application %s was created, but the service did not keep these language "+
			"codes: %s. It reports %v", id, strings.Join(missing, ", "), server["languageCodes"])
	}
	return "", nil
}

// patchApplication sends Update's PATCH, retrying throttling and server errors. The client does not
// retry PATCH in general; this one is safe to replay because it re-sends the same full body.
func patchApplication(ctx context.Context, c *client.Client, id string, body map[string]any) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		var res *client.Response
		res, err = c.Do(ctx, "PATCH", "/sdk/applications/"+id, body)
		if err == nil {
			return nil
		}
		if res != nil && res.Status != http.StatusTooManyRequests && res.Status < 500 {
			return err // a 4xx (an unsupported language, say) will not change on retry
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(attempt+1) * settlePatchBackoff):
		}
	}
	return err
}

// settlePatchBackoff is the base delay between settle PATCH attempts; a variable so tests run fast.
var settlePatchBackoff = time.Second

// applicationSettings is the `settings` object of GET /sdk/applications/{id}.
func applicationSettings(ctx context.Context, c *client.Client, id string) (map[string]any, error) {
	res, err := c.Do(ctx, "GET", "/sdk/applications/"+id, nil)
	if err != nil {
		return nil, err
	}
	s, _ := res.Body["settings"].(map[string]any)
	return s, nil
}

// jsonObject normalizes a request fragment to the shape a decoded response has ([]any, float64),
// so the two can be compared with reflect.DeepEqual.
func jsonObject(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	err = json.Unmarshal(b, &out)
	return out, err
}

// missingLanguageCodes lists the declared language codes the server does not report.
func missingLanguageCodes(declared, server map[string]any) []string {
	want, _ := declared["languageCodes"].([]any)
	have := map[string]bool{}
	got, _ := server["languageCodes"].([]any)
	for _, g := range got {
		if s, ok := g.(string); ok {
			have[s] = true
		}
	}
	var missing []string
	for _, w := range want {
		if s, ok := w.(string); ok && !have[s] {
			missing = append(missing, s)
		}
	}
	return missing
}

// summaryByID lists applications and returns the ApplicationSummary for this id — the
// read path when GET-by-id is unusable (see the 400 note in Read). The tri-state
// distinguishes "absent" from "couldn't tell", so Read never mistakes an API outage for
// a deletion, and the carried failure lets Read say WHY it could not tell.
//
// It returns the whole summary rather than just the name so Read can refresh every
// attribute the listing carries (name, description); ApplicationSummary omits `settings`
// and `flows` by design, so those cannot be refreshed from here.
//
// Hand-rolled rather than listFindErr because the id lives under either `applicationId`
// or `id` depending on the handler, and listFindErr matches one field.
func (r *applicationResource) summaryByID(ctx context.Context, c *client.Client, id string) listResult {
	res, err := c.Do(ctx, "GET", "/sdk/applications", nil)
	if err != nil {
		return listResult{found: existsUnknown, res: res, err: err}
	}
	if res == nil {
		return listResult{found: existsUnknown,
			err: fmt.Errorf("GET /sdk/applications returned neither a response nor an error")}
	}
	items, ok := res.Body["items"].([]any)
	if !ok {
		// Unexpected shape — inconclusive, not "absent". The status is part of the message
		// because this branch is only reachable on a success status: a >=400 returned an
		// error above, so what is left is a 204 or a 200 whose body was not JSON.
		return listResult{found: existsUnknown, res: res,
			err: fmt.Errorf("GET /sdk/applications → %d: response carried no \"items\" array", res.Status)}
	}
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		aid, _ := m["applicationId"].(string)
		if aid == "" {
			aid, _ = m["id"].(string)
		}
		if aid == id {
			return listResult{found: existsYes, item: m} // present (even if the summary carries no name)
		}
	}
	return listResult{found: existsNo}
}

// applySummary refreshes the attributes an ApplicationSummary carries.
func (r *applicationResource) applySummary(m *applicationModel, summary map[string]any) {
	if n, _ := summary["name"].(string); n != "" {
		m.Name = types.StringValue(n)
	}
	m.Description = refreshOptionalString(m.Description, summary["description"])
}

// refreshFlowIDs refreshes flow_ids from the response's flows[], so a flow attached or
// detached in the ACXD console becomes a visible diff.
//
// flow_ids is a positional list but the ATTACHMENT is a set — the SDK is free to return
// flows in its own order, and mirroring that order would diff against the config's order
// on an application nobody touched (the live app attaches 10 flows). So flows still
// attached keep their existing positions and only genuinely new ones are appended;
// detached flows drop out. Reordering alone is therefore correctly a no-op.
func (r *applicationResource) refreshFlowIDs(m *applicationModel, body map[string]any) {
	flows, ok := body["flows"].([]any)
	if !ok {
		// `flows` is @required on the Application shape, so an absent key means a malformed
		// or summary response — not "zero flows attached". Zeroing state here would plan a
		// destructive detach of every flow on the live application.
		return
	}
	server := make(map[string]bool, len(flows))
	order := make([]string, 0, len(flows))
	for _, f := range flows {
		fm, ok := f.(map[string]any)
		if !ok {
			continue
		}
		fid, _ := fm["flowId"].(string)
		if fid == "" || server[fid] {
			continue
		}
		server[fid] = true
		order = append(order, fid)
	}
	ids := make([]types.String, 0, len(order))
	seen := make(map[string]bool, len(order))
	for _, prior := range m.FlowIDs {
		fid := prior.ValueString()
		if !server[fid] || seen[fid] {
			continue
		}
		seen[fid] = true
		ids = append(ids, prior)
	}
	for _, fid := range order {
		if seen[fid] {
			continue
		}
		seen[fid] = true
		ids = append(ids, types.StringValue(fid))
	}
	// flow_ids is Optional, so a config that omits it leaves it NULL. Keep null rather than
	// writing an empty list, or an app with no flows would show `null -> []` on every plan.
	if len(ids) == 0 && len(m.FlowIDs) == 0 {
		return
	}
	m.FlowIDs = ids
}

// idsByName lists every application, following nextToken, and returns the ids of those named name.
func (r *applicationResource) idsByName(ctx context.Context, c *client.Client, name string) (map[string]bool, error) {
	items, err := dsListAll(ctx, c, "/sdk/applications")
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, it := range items {
		if n, _ := it["name"].(string); n != name {
			continue
		}
		if aid, _ := it["applicationId"].(string); aid != "" {
			ids[aid] = true
		} else if aid, _ := it["id"].(string); aid != "" {
			ids[aid] = true
		}
	}
	return ids, nil
}

// adoptCreated decides, after a 5xx on create, whether the POST made an application anyway. It
// returns the id to adopt, or "" with text explaining why nothing was adopted (empty when no new
// application appeared, which makes the original error the whole answer).
func (r *applicationResource) adoptCreated(ctx context.Context, c *client.Client, name string,
	before map[string]bool, berr error) (string, string) {
	if berr != nil {
		return "", fmt.Sprintf("\n\nThe service sometimes creates the application despite this error. "+
			"The provider could not list applications before the create (%v), so it cannot tell one this "+
			"request made from one that already existed, and it adopted nothing. Check the console for an "+
			"application named %q: if this request created it, import it; otherwise apply again.", berr, name)
	}
	after, aerr := r.idsByName(ctx, c, name)
	if aerr != nil {
		return "", fmt.Sprintf("\n\nThe service sometimes creates the application despite this error, but "+
			"listing applications afterwards also failed (%v), so the provider adopted nothing. Check the "+
			"console for an application named %q: if this request created it, import it; otherwise apply "+
			"again.", aerr, name)
	}
	var created []string
	for aid := range after {
		if !before[aid] {
			created = append(created, aid)
		}
	}
	switch len(created) {
	case 0:
		return "", ""
	case 1:
		return created[0], ""
	}
	sort.Strings(created)
	return "", fmt.Sprintf("\n\n%d applications named %q appeared while this create ran (%s), so the "+
		"provider cannot tell which one it made and adopted none. Check them in the console: import the "+
		"one this configuration should manage, and delete any extra.", len(created), name,
		strings.Join(created, ", "))
}

func (r *applicationResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m applicationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	res, err := c.Do(ctx, "GET", "/sdk/applications/"+m.ID.ValueString(), nil)
	if err != nil {
		if res != nil && res.Status == 404 {
			resp.State.RemoveResource(ctx)
			return
		}
		// Taken first because it must not reach the fallback below: a rejected credential
		// says nothing about the application, and degrading it to a warning leaves the plan
		// reporting "No changes" for state nothing confirmed.
		if isAuthDenial(res, err) {
			authDenialError(&resp.Diagnostics, "application "+m.ID.ValueString(), err)
			return
		}
		// KNOWN SDK BUG (the service): GET /sdk/applications/{applicationId}
		// returns 400 ValidationException "name is not in the expected format." for
		// EVERY application — the path-param validator checks the id against a *name*
		// pattern and rejects the UUID that ListApplications itself returns. Verified
		// against the healthy, deployed production app. Subresource routes
		// (.../{id}/builds, .../{id}/deployments) work fine. Fall back to
		// LIST-and-filter so read/import still works.
		if res != nil && (res.Status == 400 || res.Status == 403) {
			lr := r.summaryByID(ctx, c, m.ID.ValueString())
			switch lr.found {
			case existsYes:
				// ApplicationSummary deliberately omits the large fields, so this path can
				// only refresh name/description. settings_json and flow_ids are left as-is:
				// "not readable here" is not "unchanged", but it is certainly not a reason
				// to blank them. Reached only when the full GET fails; that GET answers 200 on
				// the service today, so this is the degraded path, not the
				// normal one.
				r.applySummary(&m, lr.item)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			case existsNo:
				resp.State.RemoveResource(ctx)
			case existsUnknown:
				// The LIST call ALSO failed, so we cannot tell whether the application
				// still exists. PRESERVE STATE — never infer deletion from a failed
				// check. Previously this returned "" for both a failed LIST and a
				// genuine absence, so one 5xx blip would drop a live application from
				// state and the next apply would try to re-create it down the
				// CreateApplication path (which has its own 500-on-success history).
				if lr.authDenied() {
					authDenialError(&resp.Diagnostics, "application "+m.ID.ValueString(), lr.err)
					return
				}
				degradedReadWarning(&resp.Diagnostics, "application "+m.ID.ValueString(), err, lr)
				m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
				resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
			}
			return
		}
		resp.Diagnostics.AddError("Read application failed", err.Error())
		return
	}
	// Full GetApplication: refresh everything we manage so an ACXD-console edit shows up
	// as a diff. Previously only `name` was refreshed, which meant a flow attached or a
	// defaultFlow repointed in the console was invisible to `terraform plan` forever.
	r.applySummary(&m, res.Body)
	applyReadSettings(&m, res.Body["settings"])
	warnOnTypedSettingsDrift(&m, res.Body["settings"], &resp.Diagnostics)
	r.refreshFlowIDs(&m, res.Body)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *applicationResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m applicationModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	body, err := m.body()
	if err != nil {
		resp.Diagnostics.AddError("Invalid application", err.Error())
		return
	}
	// `id` is Computed, so the PLAN value is unknown/empty on update — using it built
	// the path "/sdk/applications/" (no id) → 403 "Missing Authentication Token"
	// (unmatched route). The server-assigned id lives in STATE. Same bug class as
	// knowledge_base.Update.
	var prior applicationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := prior.ID.ValueString()
	if id == "" {
		id = m.ID.ValueString()
	}
	if id == "" {
		resp.Diagnostics.AddError("Update application failed", "no application id in state; cannot PATCH")
		return
	}
	clearRemovedString(body, "description", m.Description, prior.Description)
	if _, err := c.Do(ctx, "PATCH", "/sdk/applications/"+id, body); err != nil {
		resp.Diagnostics.AddError("Update application failed", err.Error())
		return
	}
	m.ID = types.StringValue(id)
	m.WorkspaceID = resolveWorkspaceID(c, m.WorkspaceID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *applicationResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m applicationModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := scopedClient(r.c, m.WorkspaceID)
	if res, err := c.Do(ctx, "DELETE", "/sdk/applications/"+m.ID.ValueString(), nil); err != nil {
		if res == nil || res.Status != 404 {
			resp.Diagnostics.AddError("Delete application failed", err.Error())
		}
	}
}

func (r *applicationResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// applyReadSettings decides which of the two settings representations a Read may touch.
// Extracted so the decision is unit-testable: getting it wrong produces a permanent diff that
// cascades into replacing the build and deployment (see the test of the same name).
func applyReadSettings(m *applicationModel, serverSettings any) {
	switch {
	case m.Settings != nil:
		// The config uses the TYPED `settings` block, so the deprecated `settings_json`
		// mirror must be left alone. Populating it here (which the import branch below
		// used to do, since settings_json is null in this case) invented a value the
		// config never declared: the next plan then wanted to REMOVE settings_json, which
		// made `id` "known after apply" and cascaded into replacing the build and the
		// deployment. Caught by the destroy/recreate lifecycle test — the live import
		// config uses settings_json, so it never exercised this path.
		//
		// The typed block itself stays config-authoritative in steady state, for the same
		// reason `nodes_json` does: the service materializes every ApplicationSettings
		// default it has, so adopting the response would add values the config cannot
		// produce. Consequence, recorded rather than hidden: a console edit to settings is
		// not currently detected when the typed form is used.
	case m.SettingsJSON.IsNull() || m.SettingsJSON.ValueString() == "":
		// EXCEPTION — import: neither form is in state, so take the server's settings.
		//
		// FILLS THE TYPED BLOCK, NOT THE DEPRECATED JSON MIRROR, and the difference is not cosmetic.
		// This branch used to set `settings_json`, so `terraform import` produced state in the form the
		// documentation tells you not to use — and a config using the typed block then swapped one for
		// the other on its first plan, which makes `id` "known after apply" and CASCADES INTO REPLACING
		// THE BUILD AND THE DEPLOYMENT. Importing a live application would have redeployed it. That cascade is
		// the same one the comment above this switch describes; the import branch was walking straight
		// into it.
		//
		// Found by adding an import step to TestAccApplication_typedSettingsConverges.
		//
		// WHAT THIS STILL CANNOT DO, so nobody mistakes it for exact: the service materializes every
		// ApplicationSettings default it has, so an imported application carries settings its config
		// never declared. That is unavoidable — a faithful snapshot and "exactly what a minimal config
		// would produce" are different things, and only the service knows the former. The import
		// acceptance test therefore ignores `settings` and the docs say to expect a first-plan diff.
		if raw, ok := serverSettings.(map[string]any); ok {
			if sm := settingsFromAPI(raw); sm != nil {
				m.Settings = sm
			}
		}
	default:
		// Steady state: refresh only the keys the config declares. The server materializes
		// every ApplicationSettings default it has (autoCorrection, childDirected, the
		// remaining thresholds, …), so adopting the response wholesale would add keys the
		// config cannot produce and leave an un-appliable diff on an untouched app. See
		// refreshDeclaredJSON.
		m.SettingsJSON = refreshDeclaredJSON(m.SettingsJSON, serverSettings)
	}
}

// warnOnTypedSettingsDrift reports out-of-band changes to `settings` when the TYPED form is used.
//
// The typed block is config-authoritative in steady state — Read does not copy server values into
// it, because the service materializes every ApplicationSettings default and adopting those would
// add values the config cannot produce, which is a permanent diff no apply can settle. That is the
// same call `nodes_json` makes. The cost is that a console edit to settings would otherwise be
// completely silent.
//
// So instead of mirroring values, this compares like with like: build exactly the payload the write
// path would send, project the server's settings onto only those keys, and compare. Keys we never
// send are excluded by the projection, so an in-sync application stays quiet. A difference means
// somebody changed settings outside Terraform, and the user is told which keys.
//
// A warning rather than a diff, deliberately: turning this into a diff would require writing server
// values into the typed struct, which is precisely how the settings_json convergence bug happened.
// Detection without adoption is the safe half, and silence was the actual defect.
func warnOnTypedSettingsDrift(m *applicationModel, serverSettings any, diags *diag.Diagnostics) {
	if m.Settings == nil {
		return // JSON form refreshes itself through refreshDeclaredJSON
	}
	server, ok := serverSettings.(map[string]any)
	if !ok || len(server) == 0 {
		return
	}
	want, err := settingsPayload(m.Settings, types.StringNull())
	if err != nil {
		return // an invalid config is ValidateConfig's problem, not a drift warning
	}
	// Normalized to decoded-JSON shapes first: the payload carries int64 (thresholds,
	// conversation TTL) and the server's JSON decodes as float64, so comparing them raw warned on
	// every refresh of every application that sets one.
	declared, err := jsonObject(want)
	if err != nil || len(declared) == 0 {
		return
	}
	projected, ok := projectJSON(declared, server).(map[string]any)
	if !ok {
		return
	}
	if reflect.DeepEqual(declared, projected) {
		return
	}
	drifted := make([]string, 0, len(declared))
	for k, v := range declared {
		if !reflect.DeepEqual(v, projected[k]) {
			drifted = append(drifted, k)
		}
	}
	sort.Strings(drifted)
	diags.AddWarning(
		"Application settings changed outside Terraform",
		fmt.Sprintf("The service reports different values for: %s.\n\n"+
			"The typed `settings` block is config-authoritative, so this does NOT appear as a plan "+
			"diff, and an apply with no other change to the application does not restore it. To "+
			"restore the configured values, apply any change to this application (its `description`, "+
			"say): an update re-sends every configured setting. Or update the configuration to match. "+
			"(Using `settings_json` instead would surface this as a normal diff.)", strings.Join(drifted, ", ")))
}
