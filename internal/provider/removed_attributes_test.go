// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Removing an optional attribute must settle: either the service's value goes away, or the plan never
// claimed it would. Both tests below apply removedAttributesConfig with every such attribute set, then
// without, and rely on the test framework's empty-plan check after each step, which is what failed
// forever before 1.9.1. The live twin is TestAccRemovedAttributes; this one runs against a fake that
// merges a PATCH the way the service was measured to on 2026-12-31.

// removedAttribute is one attribute the second step leaves out. path is the object's address in the
// API, with a resource address to take the id from; want is what the service holds afterwards.
type removedAttribute struct {
	addr, path, field string
	want              any // nil: absent, null or empty
}

var removedAttributes = []removedAttribute{
	// Cleared.
	{"acxd_application.t", "/sdk/applications/%s", "description", nil},
	{"acxd_guardrail.t", "/sdk/guardrails/%s", "description", nil},
	{"acxd_knowledge_base.t", "/sdk/knowledge-bases/%s", "description", nil},
	{"acxd_slot_type.t", "/sdk/slot-types/%s", "description", nil},
	{"acxd_live_sync_script.t", "/sdk/live-sync-scripts/%s", "description", nil},
	{"acxd_live_sync_script.t", "/sdk/live-sync-scripts/%s", "metadata", map[string]any{"path": "", "tags": []any{}}},
	{"acxd_workspace.t", "/sdk/workspaces/%s", "tags", nil},
	// Kept, because the service cannot clear them or because omitting them means "leave it alone".
	{"acxd_flow.t", "/sdk/flows/%s", "description", "hello"},
	{"acxd_secret.t", "/sdk/secrets/%s", "description", "hello"},
	{"acxd_role.t", "/sdk/roles/%s", "description", "hello"},
	{"acxd_guardrail.t", "/sdk/guardrails/%s", "active", false},
	{"acxd_data_request.t", "/sdk/data-requests/%s", "requestSchema", map[string]any{"type": "object"}},
	{"acxd_data_request.t", "/sdk/data-requests/%s", "responseSchema", map[string]any{"type": "object"}},
}

func removedAttributesConfig(full bool) string {
	set := func(s string) string {
		if full {
			return s
		}
		return ""
	}
	desc := set(`description = "hello"`)
	return fmt.Sprintf(`
resource "acxd_application" "t" {
  name     = "zzprobeRemoved"
  settings = { language_codes = ["en-US"] }
  %[1]s
}
resource "acxd_guardrail" "t" {
  name    = "zzprobeRemoved"
  trigger = "output"
  rules   = [{ name = "r1", detection = { method = "keyword", keywords = ["zz"] }, enforcement = { action = "flag" } }]
  %[1]s
  %[2]s
}
resource "acxd_knowledge_base" "t" {
  name               = "zzprobeRemoved"
  type               = "articles"
  main_language_code = "en-US"
  language_codes     = ["en-US"]
  %[1]s
}
resource "acxd_knowledge_base_article" "t" {
  knowledge_base_id = acxd_knowledge_base.t.id
  question          = "zz?"
  responses         = ["zz"]
  %[3]s
}
resource "acxd_knowledge_base" "docs" {
  name               = "zzprobeRemovedDocs"
  type               = "documents"
  main_language_code = "en-US"
  language_codes     = ["en-US"]
  # Not in parallel with the other one: the service refuses some concurrent creates of one type (409).
  depends_on = [acxd_knowledge_base.t]
}
resource "acxd_knowledge_base_document" "t" {
  knowledge_base_id = acxd_knowledge_base.docs.id
  document_id       = "zz.pdf"
  content_type      = "application/pdf"
  %[7]s
}
resource "acxd_slot_type" "t" {
  slot_type_id = "zzprobeRemoved"
  values       = [{ value = "alpha" }]
  %[1]s
}
resource "acxd_live_sync_script" "t" {
  name               = "zzprobe removed"
  main_language_code = "en-US"
  language_codes     = ["en-US"]
  steps              = [{ step_id = "9f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f", body = "zz", action = "continue" }]
  %[1]s
  %[4]s
}
resource "acxd_workspace" "t" {
  name = "zzprobe-removed-tags"
  %[3]s
}
resource "acxd_flow" "t" {
  flow_id    = "zzprobeRemoved"
  nodes_json = jsonencode({})
  %[1]s
}
resource "acxd_secret" "t" {
  name  = "zzprobeRemoved"
  value = "not-a-real-secret"
  %[1]s
}
# No type: the service assigns one, which used to fail the create.
resource "acxd_role" "t" {
  name = "zzprobe-removed"
  %[1]s
}
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeRemoved"
  webhook         = { implementation = "external", method = "POST", url = "https://example.com/zz" }
  %[5]s
}
# No schema_json: the service assigns one, which used to be planned as a removal forever.
resource "acxd_context_variable" "bare" {
  name       = "zzprobeRemovedBare"
  depends_on = [acxd_context_variable.t]
}
resource "acxd_context_variable" "t" {
  name = "zzprobeRemoved"
  %[6]s
}
`, desc, set("active = false"), set(`tags = ["zz"]`), set(`metadata = { path = "zz", tags = ["zz"] }`),
		set(`request_schema  = jsonencode({ type = "object" })
  response_schema = jsonencode({ type = "object" })`),
		set(`schema_json = jsonencode({ type = "boolean" })
  disallow_external_modification = true`),
		set(`customer_metadata_json = jsonencode({ source = "zz" })`))
}

// checkRemovedAttributes compares what the service holds against removedAttributes, or, before the
// removal, asserts that every field was set, so a config typo cannot make the test pass.
func checkRemovedAttributes(get func(path string) map[string]any, removed bool) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		var bad []string
		check := func(what string, got, want any) {
			switch v := got.(type) {
			case string:
				if v == "" {
					got = nil
				}
			case []any:
				if len(v) == 0 {
					got = nil
				}
			}
			if removed && !reflect.DeepEqual(got, want) {
				bad = append(bad, fmt.Sprintf("%s = %#v after removal, want %#v", what, got, want))
			}
			if !removed && got == nil {
				bad = append(bad, what+" was never set")
			}
		}
		for _, a := range removedAttributes {
			id := s.RootModule().Resources[a.addr].Primary.ID
			check(a.addr+" "+a.field, get(fmt.Sprintf(a.path, id))[a.field], a.want)
		}
		kb := s.RootModule().Resources["acxd_knowledge_base.t"].Primary.ID
		article := listItem(get("/sdk/knowledge-bases/"+kb+"/articles"), "items", "articleId",
			s.RootModule().Resources["acxd_knowledge_base_article.t"].Primary.ID)
		check("article tags", article["tags"], nil)
		docs := s.RootModule().Resources["acxd_knowledge_base.docs"].Primary.ID
		doc := listItem(get("/sdk/knowledge-bases/"+docs+"/documents"), "items", "documentId", "zz.pdf")
		check("document metadata", doc["customerMetadata"], map[string]any{})
		variable := listItem(get("/sdk/context-variables"), "items", "name", "zzprobeRemoved")
		check("context variable schema", variable["schema"], map[string]any{"type": "boolean"})
		check("context variable flag", variable["disallowExternalModification"], true)
		if len(bad) > 0 {
			return fmt.Errorf("%s", strings.Join(bad, "\n"))
		}
		return nil
	}
}

// removedAttributesSteps is the scenario both tests run. config wraps the shared configuration.
func removedAttributesSteps(config func(string) string, get func(string) map[string]any) []resource.TestStep {
	full, bare := config(removedAttributesConfig(true)), config(removedAttributesConfig(false))
	emptied := func(from, attr string) resource.TestStep {
		i := strings.Index(bare, from)
		if i < 0 {
			panic("no " + from + " in the configuration")
		}
		return resource.TestStep{
			Config:      bare[:i+len(from)] + "\n  " + attr + " = \"\"" + bare[i+len(from):],
			ExpectError: regexp.MustCompile(attr + ` cannot be removed in place`),
		}
	}
	return []resource.TestStep{
		{Config: full, Check: checkRemovedAttributes(get, false)},
		{Config: bare, Check: checkRemovedAttributes(get, true)},
		emptied(`resource "acxd_flow" "t" {`, "description"),
		emptied(`resource "acxd_secret" "t" {`, "description"),
		emptied(`resource "acxd_role" "t" {`, "description"),
		emptied(`resource "acxd_data_request" "t" {`, "request_schema"),
		emptied(`resource "acxd_context_variable" "t" {`, "schema_json"),
		// Ends on a valid configuration, which the destroy that follows needs.
		{Config: bare, PlanOnly: true},
	}
}

// fakeObjects is an in-memory API that stores any object under its path. A PATCH keeps what it does not
// carry and ignores a null; ignoresEmpty lists where it also ignores a description of "".
type fakeObjects struct {
	mu      sync.Mutex
	objects map[string]map[string]any
	n       int
}

var (
	fakeObjectIDs = map[string]string{
		"applications": "applicationId", "guardrails": "guardrailId", "knowledge-bases": "knowledgeBaseId",
		"articles": "articleId", "documents": "documentId", "slot-types": "slotTypeId", "live-sync-scripts": "liveSyncScriptId",
		"workspaces": "workspaceId", "flows": "flowId", "secrets": "name", "roles": "roleId",
		"data-requests": "dataRequestId", "context-variables": "name",
	}
	fakeObjectDefaults = map[string]map[string]any{
		"roles":             {"type": "studio"},
		"guardrails":        {"active": true, "modelType": "amazon-nova-2-lite"},
		"context-variables": {"type": "text", "schema": map[string]any{"type": "string"}},
		"live-sync-scripts": {"apiKey": "zz", "createdAt": "2026-12-31T00:00:00Z", "updatedAt": "2026-12-31T00:00:00Z"},
	}
	ignoresEmpty = map[string]bool{"flows": true, "secrets": true, "roles": true}
)

func (f *fakeObjects) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	parts := strings.Split(r.URL.Path, "/")
	last := parts[len(parts)-1]
	if idKey, ok := fakeObjectIDs[last]; ok { // a collection
		if r.Method == http.MethodPost {
			if body[idKey] == nil {
				f.n++
				body[idKey] = fmt.Sprintf("id-%d", f.n)
			}
			for k, v := range fakeObjectDefaults[last] {
				if body[k] == nil {
					body[k] = v
				}
			}
			f.objects[fmt.Sprintf("%s/%v", r.URL.Path, body[idKey])] = body
			writeJSON(w, http.StatusCreated, body)
			return
		}
		items := []any{}
		for p, o := range f.objects {
			if p[:strings.LastIndex(p, "/")] == r.URL.Path {
				items = append(items, o)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	held, ok := f.objects[r.URL.Path]
	if !ok && r.Method == http.MethodPut {
		held, ok = map[string]any{"documentId": last}, true
		f.objects[r.URL.Path] = held
	}
	switch {
	case !ok:
		writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
	case r.Method == http.MethodDelete:
		delete(f.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	default:
		if _, sent := body["description"]; !sent && r.Method == http.MethodPatch && parts[len(parts)-2] == "live-sync-scripts" {
			held["description"] = "" // the one field a PATCH clears by leaving it out
		}
		for k, v := range body {
			if v == nil || (k == "description" && v == "" && ignoresEmpty[parts[len(parts)-2]]) {
				continue
			}
			held[k] = v
		}
		writeJSON(w, http.StatusOK, held)
	}
}

func (f *fakeObjects) get(path string) map[string]any {
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, strings.NewReader("")))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func TestRemovedAttributes_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeObjects{objects: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps:                    removedAttributesSteps(func(c string) string { return woProviderBlock(srv.URL) + c }, fake.get),
	})
}

func TestClearRemovedString(t *testing.T) {
	null, empty, set, unknown := types.StringNull(), types.StringValue(""), types.StringValue("x"), types.StringUnknown()
	for name, c := range map[string]struct {
		plan, prior types.String
		sent        bool
	}{
		"removed":            {null, set, true},
		"emptied":            {empty, set, true},
		"never set":          {null, null, false},
		"already empty":      {null, empty, false},
		"changed":            {set, types.StringValue("y"), false},
		"not yet known":      {unknown, set, false},
		"added":              {set, null, false},
		"emptied while bare": {empty, null, false},
	} {
		body := map[string]any{}
		clearRemovedString(body, "description", c.plan, c.prior)
		if v, ok := body["description"]; ok != c.sent || (ok && v != "") {
			t.Errorf("%s: body = %#v, want sent = %v", name, body, c.sent)
		}
	}
}
