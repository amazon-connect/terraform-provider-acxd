// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
)

// Does a change made OUTSIDE Terraform show up in `terraform plan`?
//
// NOTHING IN THE SUITE ASKED THIS BEFORE, and every existing test passes whether or not the answer is
// yes. Create-and-apply passes because state matches the config. The framework's post-apply plan is
// empty for the same reason. `ImportStateVerify` compares state to state. `disappears` covers the
// object being DELETED out of band, which is existence, not attribute values. So a `Read` that quietly
// fails to refresh an attribute — or refreshes it from a response field the service does not actually
// return — is invisible to all of them, and shows up only as a console edit a `plan` reports as
// "No changes".
//
// That is the failure this file exists to catch, and it is the one that matters most for a provider
// sold on drift detection: silently agreeing that reality matches the configuration.
//
// A static check is not a substitute. Reading the code proves `Read` ASSIGNS an attribute; it cannot
// prove the GET response carries it. If the service omits `description`, the assignment writes null,
// and the bug looks identical to a missing assignment.
//
// Each case mutates one attribute through the SDK, exactly as a console edit would, then re-plans the
// SAME configuration. `ExpectNonEmptyPlan: true` is the assertion: an EMPTY plan fails the test,
// because an empty plan means the drift went unnoticed.

// acxdExternalEditCheck changes one field of the live object out of band, so the refresh that follows
// has something to notice. Modelled on acxdDisappearsCheck, mutating rather than deleting.
type acxdExternalEditCheck struct {
	resourceAddress string
	idAttr          string
	// itemPath builds the PATCH target from the resource's state attributes. It takes the whole
	// attribute map rather than just an id, because a child resource's path needs its parent's id too
	// — a knowledge-base article lives at /sdk/knowledge-bases/{kbId}/articles/{id}.
	itemPath func(attrs map[string]any) string
	// body is the out-of-band edit — the same shape the provider's own Update sends.
	body map[string]any
	// method defaults to PATCH; a domain whose update is a PUT can override it.
	method string
	// expect is a substring that must appear in the object after the edit, proving the edit actually
	// landed on a field the provider manages. Empty skips the confirmation, for a domain with no
	// GET-by-id.
	expect string
	// bodyFrom computes the edit when a static map cannot express it: a deployment's PATCH has to
	// resend fields whose values are only known after the apply, including one from a DIFFERENT
	// resource. `self` is this resource's attributes; `lookup` reads any address in the state.
	bodyFrom func(self map[string]any, lookup func(address, attr string) string) map[string]any
}

func (c acxdExternalEditCheck) CheckState(ctx context.Context, req statecheck.CheckStateRequest, resp *statecheck.CheckStateResponse) {
	r, err := stateResourceAtAddress(req.State, c.resourceAddress)
	if err != nil {
		resp.Error = err
		return
	}
	id, ok := r.AttributeValues[c.idAttr].(string)
	if !ok || id == "" {
		resp.Error = fmt.Errorf("%s has no %s in state, so there is nothing to edit out of band",
			c.resourceAddress, c.idAttr)
		return
	}
	cl, err := accClient()
	if err != nil {
		resp.Error = fmt.Errorf("could not build a client to edit %s out of band: %w", id, err)
		return
	}
	method := c.method
	if method == "" {
		method = "PATCH"
	}
	path := c.itemPath(r.AttributeValues)
	body := c.body
	if c.bodyFrom != nil {
		lookup := func(address, attr string) string {
			other, err := stateResourceAtAddress(req.State, address)
			if err != nil {
				return ""
			}
			v, _ := other.AttributeValues[attr].(string)
			return v
		}
		body = c.bodyFrom(r.AttributeValues, lookup)
	}
	// A FAILED EDIT MUST FAIL THE TEST. If the out-of-band change never landed there is no drift to
	// detect, and the empty plan that follows would look like a pass — the test would assert nothing
	// while appearing to assert everything.
	if _, err := cl.Do(ctx, method, path, body); err != nil {
		resp.Error = fmt.Errorf("out-of-band %s %s failed, so the drift scenario was never set up "+
			"and a passing test would be meaningless: %w", method, path, err)
		return
	}

	// AND SO MUST AN EDIT THAT SUCCEEDS WHILE CHANGING NOTHING, which is a distinct failure and the
	// one that actually bit. `acxd_modality` keeps its managed fields nested under `schema`, so a
	// top-level {"description": ...} PATCH returned 200 and touched nothing. The plan was then
	// legitimately empty — and the test reported it as the provider failing to detect drift, which
	// was a false accusation against working code.
	//
	// Reading the object back turns "the scenario was set up" from an assumption into a check. The
	// comparison is deliberately crude — is the new value present anywhere in the response — because
	// the alternative is teaching this helper the shape of every domain, and the question it needs to
	// answer is only "did anything actually change".
	if c.expect != "" {
		res, err := cl.Do(ctx, "GET", path, nil)
		if err != nil || res == nil {
			// Not every domain has a GET-by-id. Nothing can be confirmed here, so say so rather than
			// implying the edit was verified.
			return
		}
		if !strings.Contains(string(res.Raw), c.expect) {
			resp.Error = fmt.Errorf("the out-of-band %s %s was ACCEPTED but changed nothing: %q does "+
				"not appear in the object afterwards. The edit is aimed at the wrong field — fix the "+
				"case rather than concluding the provider missed the drift, which is what an empty "+
				"plan would otherwise look like", method, path, c.expect)
		}
	}
}

// driftCase is one resource: how to create it, how to edit it out of band, and where.
//
// Adding a resource is the four fields below. That was the point of generalizing the harness — the
// first version of this file hand-wrote a whole test per resource, which is why it covered three.
type driftCase struct {
	name     string // resource type, for the subtest name
	config   string // a minimal configuration that creates it
	address  string // resource address in the config
	idAttr   string // state attribute holding the id used in the path
	path     func(map[string]any) string
	edit     map[string]any                                                   // the out-of-band change
	expect   string                                                           // must appear in the object afterwards; proves the edit landed
	bodyFrom func(map[string]any, func(string, string) string) map[string]any // edit needs state
	method   string                                                           // "" means PATCH
}

// The out-of-band value is distinctive so a passing test cannot be a coincidence: the plan has to be
// non-empty *because* of this edit.
const driftEdit = "edited outside terraform"

func driftCases() []driftCase {
	return []driftCase{
		{
			// Documented in the schema as "refreshed on read, so a console edit shows up in
			// `terraform plan`" — a claim that had no test. nodesJSONA is the suite's known-good node
			// map: a `start` node wired to a `basic` one. A flow with no start node is a 400.
			name:    "acxd_flow",
			address: "acxd_flow.drift",
			idAttr:  "flow_id",
			config: fmt.Sprintf(`resource "acxd_flow" "drift" {
  flow_id            = "zzprobeAccDriftFlow"
  description        = "set by terraform"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
%s
EOT
}`, nodesJSONA),
			path:   itemUnder("/sdk/flows", "flow_id"),
			edit:   map[string]any{"description": driftEdit},
			expect: driftEdit,
		},
		{
			// The fragile read path: this domain has no GET-by-id, so detection depends entirely on
			// the LIST summary carrying `description`. If it did not, an edit would be undetectable
			// and only a live test could reveal it.
			name:    "acxd_analytics_tag",
			address: "acxd_analytics_tag.drift",
			idAttr:  "name",
			config: `resource "acxd_analytics_tag" "drift" {
  name        = "zzprobeAccDriftTag"
  type        = "positive"
  description = "set by terraform"
}`,
			path:   itemUnder("/sdk/analytics-tags", "name"),
			edit:   map[string]any{"description": driftEdit},
			expect: driftEdit,
		},
		{
			// Server-id-keyed with a real GET — the control. If this one fails the harness is wrong
			// rather than the resource.
			name:    "acxd_knowledge_base",
			address: "acxd_knowledge_base.drift",
			idAttr:  "id",
			config: `resource "acxd_knowledge_base" "drift" {
  name = "zzprobeAccDriftKB"
  type = "articles"
}`,
			path:   itemUnder("/sdk/knowledge-bases", "id"),
			edit:   map[string]any{"name": "zzprobeAccDriftKBedited"},
			expect: "zzprobeAccDriftKBedited",
		},
		{
			name:    "acxd_application",
			address: "acxd_application.drift",
			idAttr:  "id",
			config: `resource "acxd_application" "drift" {
  name        = "zzprobeAccDriftApp"
  description = "set by terraform"
  settings    = { language_codes = ["en-US"] }
}`,
			path:   itemUnder("/sdk/applications", "id"),
			edit:   map[string]any{"description": driftEdit},
			expect: driftEdit,
		},
		{
			name:    "acxd_slot_type",
			address: "acxd_slot_type.drift",
			idAttr:  "slot_type_id",
			config: `resource "acxd_slot_type" "drift" {
  slot_type_id = "zzprobeAccDriftSlot"
  description  = "set by terraform"
  values       = [{ value = "alpha" }]
}`,
			path: itemUnder("/sdk/slot-types", "slot_type_id"),
			// `values` is required on PATCH — a description-only body is a 400. Resent unchanged, so
			// the description is the only thing that actually differs.
			edit: map[string]any{
				"description": driftEdit,
				"values":      []any{map[string]any{"value": "alpha"}},
			},
			expect: driftEdit,
		},
		{
			name:    "acxd_guardrail",
			address: "acxd_guardrail.drift",
			idAttr:  "id",
			config: `resource "acxd_guardrail" "drift" {
  name        = "zzprobeAccDriftGuardrail"
  trigger     = "output"
  description = "set by terraform"
  active      = false

  rules = [{
    name        = "probe-rule"
    description = "probe"
    active      = true
    detection = {
      method  = "regex"
      pattern = "[a-z]+@[a-z]+\\.com"
    }
    enforcement = {
      action = "mask"
    }
  }]
}`,
			path:   itemUnder("/sdk/guardrails", "id"),
			edit:   map[string]any{"description": driftEdit},
			expect: driftEdit,
		},
		{
			name:    "acxd_modality",
			address: "acxd_modality.drift",
			idAttr:  "modality_id",
			config: `resource "acxd_modality" "drift" {
  modality_id     = "zzprobeAccDriftModality"
  type            = "object"
  description     = "set by terraform"
  properties_json = jsonencode({ title = { type = "string" } })
}`,
			path: itemUnder("/sdk/modalities", "modality_id"),
			// NESTED UNDER `schema`, which is why the harness now confirms an edit landed: a top-level
			// {"description": ...} PATCH here returns 200 and changes nothing the provider manages, and
			// the empty plan that follows looks exactly like a provider bug. It is not one.
			edit: map[string]any{"schema": map[string]any{
				"type":        "object",
				"description": driftEdit,
				"properties":  map[string]any{"title": map[string]any{"type": "string"}},
			}},
			expect: driftEdit,
		},
		{
			name:    "acxd_role",
			address: "acxd_role.drift",
			idAttr:  "id",
			config: `resource "acxd_role" "drift" {
  name        = "zzprobe Acc Drift Role"
  type        = "studio"
  description = "set by terraform"
}`,
			path:   itemUnder("/sdk/roles", "id"),
			edit:   map[string]any{"description": driftEdit},
			expect: driftEdit,
		},
		{
			// An identity rather than a configuration object. Created with no API tokens, so the
			// destroy at the end is not blocked by the 409 that tokens cause.
			name:    "acxd_programmatic_user",
			address: "acxd_programmatic_user.drift",
			idAttr:  "id",
			config: `resource "acxd_programmatic_user" "drift" {
  name         = "zzprobeAccDriftUser"
  account_role = "administrator"
}`,
			path:   itemUnder("/sdk/programmatic-users", "id"),
			edit:   map[string]any{"name": "zzprobeAccDriftUserEdited"},
			expect: "zzprobeAccDriftUserEdited",
		},
		{
			// A CHILD resource, which is why itemPath takes the whole attribute map: the path needs
			// the parent knowledge base's id as well as the article's.
			name:    "acxd_knowledge_base_article",
			address: "acxd_knowledge_base_article.drift",
			idAttr:  "id",
			config: `resource "acxd_knowledge_base" "drift_parent" {
  name = "zzprobeAccDriftArticleKB"
  type = "articles"
}

resource "acxd_knowledge_base_article" "drift" {
  knowledge_base_id = acxd_knowledge_base.drift_parent.id
  question          = "set by terraform?"
  responses         = ["yes"]
}`,
			path: childUnder("/sdk/knowledge-bases", "knowledge_base_id", "articles", "id"),
			// Two shape traps in one edit. `question` is a STRING in the provider schema and an
			// OBJECT on the wire — {"text": ...} — which the resource flattens on read, so a bare
			// string is a 400. And a PARTIAL body is a 500 ("Failed to update knowledge base
			// article"), so `responses` is resent unchanged, mirroring what the resource's own Update
			// sends. Same trap as slot-types, which rejects a body without `values`.
			edit: map[string]any{
				"question":  map[string]any{"text": driftEdit + "?"},
				"responses": []any{map[string]any{"type": "text", "body": "yes"}},
			},
			expect: driftEdit,
		},
		{
			// A JSON attribute rather than a scalar, so this also checks that drift INSIDE a JSON
			// document is noticed rather than smoothed away by jsonSemanticEquality. The PATCH resends
			// `type` and `webhook` because the provider's own Update sends a full body and a partial
			// one is rejected.
			name:    "acxd_data_request",
			address: "acxd_data_request.drift",
			idAttr:  "data_request_id",
			config: `resource "acxd_data_request" "drift" {
  data_request_id = "zzprobeAccDriftDR"
  type            = "object"

  webhook = {
    implementation = "external"
    method         = "POST"
    send_context   = false
    environments = {
      production = { url = "https://example.com/webhook/" }
    }
  }

  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`,
			path: itemUnder("/sdk/data-requests", "data_request_id"),
			edit: map[string]any{
				"type": "object",
				"webhook": map[string]any{
					"implementation": "external",
					"method":         "POST",
					"sendContext":    false,
					"environments": map[string]any{
						"production": map[string]any{"url": "https://example.com/webhook/"},
					},
				},
				// Changes the type of a DECLARED key (`properties.ok`) rather than adding a new one.
				// refreshDeclaredJSON projects the response onto the keys the config declares, so an
				// added key is deliberately invisible — that is what stops the service's own schema
				// defaults from manufacturing a permanent diff. A changed declared value is the drift
				// a caller actually needs to see.
				"responseSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"ok": map[string]any{"type": "string"}},
				},
			},
			expect: `"string"`,
		},
		{
			// `disallow_external_modification` is set in the config ON PURPOSE. hydrate only refreshes
			// it when it is already non-null in state — so a config that omitted it would make this
			// test pass for the wrong reason, by never looking.
			name:    "acxd_context_variable",
			address: "acxd_context_variable.drift",
			idAttr:  "name",
			config: `resource "acxd_context_variable" "drift" {
  name                           = "zzprobeAccDriftCtx"
  schema_json                    = jsonencode({ type = "string" })
  disallow_external_modification = false
}`,
			path: itemUnder("/sdk/context-variables", "name"),
			edit: map[string]any{
				"type":                         "string",
				"schema":                       map[string]any{"type": "string"},
				"disallowExternalModification": true,
			},
			expect: `"disallowExternalModification":true`,
		},
		{
			// THE MOST CONSEQUENTIAL CASE. Re-pointing a deployment at a different build is the change
			// that decides which build serves traffic, and the provider used not to notice it: Read
			// refreshed `build_id` only when it was empty, so an out-of-band re-point produced a clean
			// plan. Two builds exist here purely so there is a second one to move to.
			//
			// `environment` is `development` rather than `production` on purpose: the fixture is
			// disposable and nothing about this test should touch an alias that could route real
			// traffic.
			name:    "acxd_application_deployment",
			address: "acxd_application_deployment.drift",
			idAttr:  "id",
			// A FLOW IS PART OF THE FIXTURE, not decoration: `POST /builds` answers
			// "Cannot build an application with no flows. Add at least one flow before building."
			config: `resource "acxd_flow" "drift_dep_flow" {
  flow_id            = "zzprobeAccDriftDepFlow"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
` + nodesJSONA + `
EOT
}

resource "acxd_application" "drift_dep_app" {
  name     = "zzprobeAccDriftDepApp"
  flow_ids = [acxd_flow.drift_dep_flow.flow_id]

  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]
    default_flows  = { welcome = { flow_id = acxd_flow.drift_dep_flow.flow_id } }
  }
}

resource "acxd_application_build" "drift_b1" {
  application_id = acxd_application.drift_dep_app.id
  version        = "v0.0.1"
  content_hash   = "drift-one"
}

resource "acxd_application_build" "drift_b2" {
  application_id = acxd_application.drift_dep_app.id
  version        = "v0.0.2"
  content_hash   = "drift-two"
  depends_on     = [acxd_application_build.drift_b1]
}

resource "acxd_application_deployment" "drift" {
  application_id = acxd_application.drift_dep_app.id
  build_id       = acxd_application_build.drift_b1.build_id
  environment    = "development"
  language_codes = ["en-US"]
}`,
			path: childUnder("/sdk/applications", "application_id", "deployments", "id"),
			// The PATCH must resend the whole deployment body, and the target build id is only known
			// after the apply — hence bodyFrom. `drift_build_id` is surfaced by the output below.
			bodyFrom: func(self map[string]any, lookup func(string, string) string) map[string]any {
				return map[string]any{
					// The OTHER build — the whole point of the edit.
					"buildIdentifier":   lookup("acxd_application_build.drift_b2", "build_id"),
					"environment":       self["environment"],
					"languageCodes":     []any{"en-US"},
					"analyticsTags":     []any{},
					"contextAttributes": []any{},
				}
			},
		},
		{
			// A THROWAWAY VALUE, and the same practice TestAccTypedSecret already established: real
			// secret material never belongs in a fixture. `description` is the drifting attribute
			// because `value` cannot be one — the API never returns it, which is also why this resource
			// has no import step.
			//
			// The PATCH resends `name` and `secretValue` because the body requires them; only the
			// description differs, and it is the same throwaway value the config sets.
			name:    "acxd_secret",
			address: "acxd_secret.drift",
			idAttr:  "name",
			config: `resource "acxd_secret" "drift" {
  name        = "zzprobeAccDriftSecret"
  value       = "not-a-real-secret-drift-probe"
  description = "set by terraform"
}`,
			path: itemUnder("/sdk/secrets", "name"),
			edit: map[string]any{
				"name":        "zzprobeAccDriftSecret",
				"secretValue": "not-a-real-secret-drift-probe",
				"description": driftEdit,
			},
			expect: driftEdit,
		},
		{
			// THE SWEEPER IS DELIBERATELY NOT INVOLVED, and must stay that way. `acxd_workspace` has no
			// entry in accProbes because the sweeper bulk-deletes by prefix and this collection holds
			// other teams' tenancies — a sweep here could destroy someone's entire workspace. A
			// resource.Test never calls the sweeper: it creates one workspace and destroys exactly that
			// one, by id. So this adds coverage without touching the constraint. Do not "finish the job"
			// by adding a sweeper entry.
			//
			// Lower stakes than the rest of the table, which is worth saying: a workspace renamed out of
			// band breaks nothing, unlike a deployment pointed at the wrong build. This is here for
			// completeness.
			name:    "acxd_workspace",
			address: "acxd_workspace.drift",
			idAttr:  "id",
			config: `resource "acxd_workspace" "drift" {
  name = "zzprobeAccDriftWS"
}`,
			path:   itemUnder("/sdk/workspaces", "id"),
			edit:   map[string]any{"name": "zzprobeAccDriftWSedited"},
			expect: "zzprobeAccDriftWSedited",
		},
		{
			// The newest resource family gets the same treatment as the rest, rather than being trusted
			// because it is new. `steps` is deliberately NOT the drifting attribute: the resource does
			// not refresh it (projecting a step list back onto a configuration is how permanent diffs
			// get made, the same call acxd_flow made for nodes_json), so a step edit would legitimately
			// produce an empty plan and the harness would report it as a bug.
			name:    "acxd_live_sync_script",
			address: "acxd_live_sync_script.drift",
			idAttr:  "id",
			config: `resource "acxd_live_sync_script" "drift" {
  name        = "zzprobe acc drift ls"
  description = "set by terraform"
  steps = [{
    step_id = "9f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f"
    body    = "step body"
  }]
}`,
			path:   itemUnder("/sdk/live-sync-scripts", "id"),
			edit:   map[string]any{"description": driftEdit},
			expect: driftEdit,
		},
		{
			// A child resource, and the one whose drift matters most in this family: re-pointing a
			// deployment decides what a customer's browser actually runs. The PATCH sends the full body
			// because a partial one is a 500 here.
			name:    "acxd_live_sync_script_deployment",
			address: "acxd_live_sync_script_deployment.drift",
			idAttr:  "id",
			config: `resource "acxd_live_sync_script" "drift_dep_script" {
  name = "zzprobe acc drift ls dep"
  steps = [{
    step_id = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
    body    = "step body"
  }]
}

resource "acxd_live_sync_script_build" "drift_b1" {
  live_sync_script_id = acxd_live_sync_script.drift_dep_script.id
  language_codes      = ["en-US"]
  content_hash        = "drift-ls-one"
}

resource "acxd_live_sync_script_build" "drift_b2" {
  live_sync_script_id = acxd_live_sync_script.drift_dep_script.id
  language_codes      = ["en-US"]
  content_hash        = "drift-ls-two"
  depends_on          = [acxd_live_sync_script_build.drift_b1]
}

resource "acxd_live_sync_script_deployment" "drift" {
  live_sync_script_id = acxd_live_sync_script.drift_dep_script.id
  build_id            = acxd_live_sync_script_build.drift_b1.build_id
  environment         = "development"
  language_codes      = ["en-US"]
}`,
			path: childUnder("/sdk/live-sync-scripts", "live_sync_script_id", "deployments", "id"),
			bodyFrom: func(self map[string]any, lookup func(string, string) string) map[string]any {
				return map[string]any{
					"buildIdentifier": lookup("acxd_live_sync_script_build.drift_b2", "build_id"),
					"environment":     self["environment"],
					"languageCodes":   []any{"en-US"},
					"analyticsTags":   []any{},
				}
			},
		},
	}
}

// TestAccExternalDrift runs every case: create, edit out of band, re-plan the same configuration.
//
// Subtests rather than one test per resource so the table is the only thing to edit, and so a failure
// names the resource. Each subtest is a full apply-and-destroy cycle against the live service.
func TestAccExternalDrift(t *testing.T) {
	skipUnlessAcc(t)
	for _, tc := range driftCases() {
		t.Run(tc.name, func(t *testing.T) {
			resource.Test(t, resource.TestCase{
				PreCheck:                 func() { testAccPreCheck(t) },
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps: []resource.TestStep{{
					Config: tc.config,
					ConfigStateChecks: []statecheck.StateCheck{
						acxdExternalEditCheck{
							resourceAddress: tc.address,
							idAttr:          tc.idAttr,
							itemPath:        tc.path,
							body:            tc.edit,
							expect:          tc.expect,
							bodyFrom:        tc.bodyFrom,
							method:          tc.method,
						},
					},
					// An EMPTY plan here is the failure: it means the refresh did not notice a change
					// that really happened.
					ExpectNonEmptyPlan: true,
				}},
			})
		})
	}
}

// NOT COVERED — two of seventeen, and neither is a gap that work would close. Both established by
// probing rather than assumed.
//
//   - acxd_application_build — NO UPDATE EXISTS. `buildResource.Update` is a hard error whose message
//     is "builds are immutable; every mutable attribute is ForceNew, so reaching Update is a provider
//     bug". There is no in-place field for an external edit to change, so a drift test is not
//     applicable rather than missing.
//
//   - acxd_knowledge_base_document — the managed attributes CANNOT be changed out of band, verified
//     live. `content_type` is pinned by the document id's extension: PUT-ing application/pdf over a
//     `.txt` registration is refused with "MIME type application/pdf does not match expected type for
//     .txt", and an extensionless id is refused outright with "File type ... is not allowed" — so no
//     MIME value exists that both differs from the original and is accepted. `customer_metadata_json`
//     is worse: ListKnowledgeBaseDocuments does not return `customerMetadata` at all (the summary
//     carries contentType, uploadStatus, timestamps, inputFormat and inputEncoding, nothing more), and
//     this domain has no GET-by-id, so the service exposes no way to observe metadata drift at all.
//
//     Read was fixed anyway, because the CAUSE was the same bug found in data_request and deployment:
//     content_type was hydrated only when null, so the import branch was doing duty as the only
//     refresh. It now refreshes unconditionally. That fix is deliberately NOT claimed as verified
//     end to end, since the service will not let the attribute change.

// itemUnder builds `<collection>/<the attribute named idAttr>`, the shape almost every resource uses.
func itemUnder(collection, idAttr string) func(map[string]any) string {
	return func(attrs map[string]any) string {
		id, _ := attrs[idAttr].(string)
		return collection + "/" + id
	}
}

// childUnder builds a nested path — `<collection>/<parent>/<childCollection>/<id>` — for a resource
// that lives under a parent.
func childUnder(collection, parentAttr, childCollection, idAttr string) func(map[string]any) string {
	return func(attrs map[string]any) string {
		parent, _ := attrs[parentAttr].(string)
		id, _ := attrs[idAttr].(string)
		return collection + "/" + parent + "/" + childCollection + "/" + id
	}
}
