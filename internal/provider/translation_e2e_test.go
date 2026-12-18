// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
)

// fakeI18n is the translations and languages API as measured live on 2026-12-18: PUT replaces the
// map for (resource, language), GET of an unset language is an empty map, GET of the main language
// is the resource's own text, the service fills skipTranslation/translated with false, and nothing
// checks ids or whether the language is enabled.
type fakeI18n struct {
	mu        sync.Mutex
	store     map[string]any // "type/id/lang" -> member content
	languages []string
	puts      []map[string]any
}

const (
	i18nNode = "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	i18nMsg  = "5c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e6f"
)

func newFakeI18n(t *testing.T) (*fakeI18n, *httptest.Server) {
	t.Helper()
	f := &fakeI18n{store: map[string]any{
		"flow/greetFlow/en-US": map[string]any{i18nNode: map[string]any{i18nMsg: map[string]any{"text": "Hello.", "skipTranslation": false, "translated": false}}},
	}, languages: []string{"en-US", "es-US"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/sdk/flows/greetFlow":
			writeJSON(w, http.StatusOK, map[string]any{"flowId": "greetFlow", "mainLanguageCode": "en-US"})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/sdk/flows/"):
			writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
		case r.Method == http.MethodGet && r.URL.Path == "/sdk/languages":
			writeJSON(w, http.StatusOK, map[string]any{"languageCodes": f.languages})
		case r.Method == http.MethodPut && r.URL.Path == "/sdk/languages":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			f.puts = append(f.puts, b)
			f.languages = nil
			for _, x := range b["languageCodes"].([]any) {
				f.languages = append(f.languages, x.(string))
			}
			writeJSON(w, http.StatusOK, map[string]any{"languageCodes": f.languages})
		case r.Method == http.MethodGet && r.URL.Path == "/sdk/translations":
			q := r.URL.Query()
			rt := q.Get("resourceType")
			if rt == "flow" && q.Get("resourceIdentifier") != "greetFlow" {
				writeJSON(w, http.StatusNotFound, map[string]any{"message": "not found"})
				return
			}
			v, ok := f.store[rt+"/"+q.Get("resourceIdentifier")+"/"+q.Get("languageCode")]
			if !ok {
				v = emptyTranslations(rt)
			}
			writeJSON(w, http.StatusOK, map[string]any{"translations": map[string]any{rt: withServerDefaults(rt, v)}})
		case r.Method == http.MethodPut && r.URL.Path == "/sdk/translations":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			f.puts = append(f.puts, b)
			rt := b["resourceType"].(string)
			key := rt + "/" + b["resourceIdentifier"].(string) + "/" + b["languageCode"].(string)
			if strings.HasSuffix(key, "/en-US") {
				writeJSON(w, http.StatusOK, map[string]any{"status": "SUCCEEDED"}) // accepted and ignored
				return
			}
			f.store[key] = b["translations"].(map[string]any)[rt]
			writeJSON(w, http.StatusOK, map[string]any{"status": "SUCCEEDED"})
		default:
			writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

// withServerDefaults mimics the service returning skipTranslation/translated as false when unset,
// and reordering keys (JSON maps carry no order anyway).
func withServerDefaults(rt string, v any) any {
	if rt != "flow" {
		return v
	}
	nodes, _ := v.(map[string]any)
	out := map[string]any{}
	for n, msgs := range nodes {
		mm, _ := msgs.(map[string]any)
		om := map[string]any{}
		for id, msg := range mm {
			o := map[string]any{"skipTranslation": false, "translated": false}
			for k, x := range msg.(map[string]any) {
				o[k] = x
			}
			om[id] = o
		}
		out[n] = om
	}
	return out
}

func i18nProvider(url string) string {
	return fmt.Sprintf("provider \"acxd\" {\n  endpoint     = %q\n  api_token    = \"fake-token-for-local-test\"\n  workspace_id = \"w\"\n}\n", url)
}

func flowTranslation(lang, text string) string {
	return fmt.Sprintf(`
resource "acxd_translation" "es" {
  resource_type       = "flow"
  resource_identifier = "greetFlow"
  language_code       = %q
  # Formatted differently from what the service returns, and without the flags it adds.
  translations_json = jsonencode({
    %q = {
      %q = { text = %q }
    }
  })
}
`, lang, i18nNode, i18nMsg, text)
}

func TestTranslation_LifecycleAgainstTheMeasuredService(t *testing.T) {
	requireTerraformBinary(t)
	f, srv := newFakeI18n(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// Create, then the framework's own refresh+plan must be empty although the service
			// added flags and the JSON is formatted differently.
			{Config: i18nProvider(srv.URL) + flowTranslation("es-US", "Hola.")},
			// An edit is an in-place update, not a replacement.
			{
				Config: i18nProvider(srv.URL) + flowTranslation("es-US", "Hola de nuevo."),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_translation.es", plancheck.ResourceActionUpdate),
				}},
			},
			// Translations lost when their resource is replaced show as drift and are put back.
			{
				PreConfig: func() {
					f.mu.Lock()
					delete(f.store, "flow/greetFlow/es-US")
					f.mu.Unlock()
				},
				Config: i18nProvider(srv.URL) + flowTranslation("es-US", "Hola de nuevo."),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_translation.es", plancheck.ResourceActionUpdate),
				}},
			},
			// Import by type/identifier/language reads the same translation back.
			{
				ResourceName:            "acxd_translation.es",
				ImportState:             true,
				ImportStateId:           "flow/greetFlow/es-US",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"translations_json"}, // the service's formatting, compared by meaning above
			},
		},
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	got, _ := json.Marshal(f.store["flow/greetFlow/es-US"])
	if string(got) != "{}" {
		t.Errorf("destroy must write an empty translation; the service holds %s", got)
	}
}

func TestTranslation_MainLanguageIsRefused(t *testing.T) {
	requireTerraformBinary(t)
	_, srv := newFakeI18n(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config:      i18nProvider(srv.URL) + flowTranslation("en-US", "Hello again."),
			ExpectError: regexp.MustCompile(`language_code is the resource's main language`),
		}},
	})
}

func TestTranslation_MissingResourceIsAnError(t *testing.T) {
	requireTerraformBinary(t)
	_, srv := newFakeI18n(t)
	cfg := strings.Replace(flowTranslation("es-US", "Hola."), `"greetFlow"`, `"noSuchFlow"`, 1)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps:                    []resource.TestStep{{Config: i18nProvider(srv.URL) + cfg, ExpectError: regexp.MustCompile(`Translated resource not found`)}},
	})
}

func TestTranslation_ShapeIsCheckedAtPlanTime(t *testing.T) {
	requireTerraformBinary(t)
	_, srv := newFakeI18n(t)
	cfg := `
resource "acxd_translation" "s" {
  resource_type       = "slotType"
  resource_identifier = "zzSlot"
  language_code       = "es-US"
  translations_json   = jsonencode({ value = "Coche" })
}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps:                    []resource.TestStep{{Config: i18nProvider(srv.URL) + cfg, PlanOnly: true, ExpectError: regexp.MustCompile(`JSON list of objects`)}},
	})
}

// The two warnings are not visible to the test framework, so they are checked on preflight itself.
func TestTranslation_PreflightWarnsAboutUnknownIDsAndDisabledLanguages(t *testing.T) {
	f, srv := newFakeI18n(t)
	f.languages = []string{"en-US"}
	c, err := client.New(client.Config{Endpoint: srv.URL, APIToken: "fake", WorkspaceID: "w"})
	if err != nil {
		t.Fatal(err)
	}
	m := &translationModel{ResourceType: types.StringValue("flow"), ResourceIdentifier: types.StringValue("greetFlow"), LanguageCode: types.StringValue("fr-CA")}
	content := map[string]any{i18nNode: map[string]any{i18nMsg: map[string]any{"text": "Bonjour."}, "00000000-0000-4000-8000-000000000000": map[string]any{"text": "?"}}}
	var diags diag.Diagnostics
	(&translationResource{c: c}).preflight(t.Context(), c, m, content, &diags)
	if diags.HasError() {
		t.Fatalf("unexpected error: %v", diags)
	}
	var summaries []string
	for _, d := range diags.Warnings() {
		summaries = append(summaries, d.Summary()+": "+d.Detail())
	}
	all := strings.Join(summaries, "\n")
	if !strings.Contains(all, "Translation names ids the resource does not have") || !strings.Contains(all, "00000000-0000-4000-8000-000000000000") {
		t.Errorf("no warning about the message id the flow does not have:\n%s", all)
	}
	if !strings.Contains(all, "Language not enabled in the workspace") {
		t.Errorf("no warning about fr-CA not being enabled:\n%s", all)
	}
}

func TestCanonicalTranslations_OrderFormattingAndDefaultsDoNotMatter(t *testing.T) {
	a, _ := parseTranslations("slotType", `[{"valueId":"b","value":"Casa","synonyms":["hogar","vivienda"]},{"valueId":"a","value":"Coche"}]`)
	b, _ := parseTranslations("slotType", `[ {"value":"Coche","valueId":"a","translated":false,"skipTranslation":false},
	  {"valueId":"b","value":"Casa","synonyms":["vivienda","hogar"],"translated":false} ]`)
	if canonicalTranslations("slotType", a) != canonicalTranslations("slotType", b) {
		t.Errorf("same slot type translation compared unequal:\n%s\n%s", canonicalTranslations("slotType", a), canonicalTranslations("slotType", b))
	}
	c, _ := parseTranslations("slotType", `[{"valueId":"a","value":"Auto"}]`)
	if canonicalTranslations("slotType", a) == canonicalTranslations("slotType", c) {
		t.Error("different translations compared equal")
	}
	j1, _ := parseTranslations("journey", `[{"stepId":"s2","body":"Adiós"},{"stepId":"s1","body":"Hola"}]`)
	j2, _ := parseTranslations("journey", `[{"stepId":"s1","body":"Hola","translated":false},{"stepId":"s2","body":"Adiós"}]`)
	if canonicalTranslations("journey", j1) != canonicalTranslations("journey", j2) {
		t.Error("same journey translation compared unequal")
	}
	// Knowledge base articles come back with both flags set to false (found by TestAccTranslation).
	k1, _ := parseTranslations("knowledgeBase", `[{"articleId":"a1","question":{"text":"¿Horario?"},"responses":[{"type":"text","body":"9-5"}]}]`)
	k2, _ := parseTranslations("knowledgeBase", `[{"articleId":"a1","question":{"text":"¿Horario?"},"responses":[{"type":"text","body":"9-5"}],"skipTranslation":false,"translated":false}]`)
	if canonicalTranslations("knowledgeBase", k1) != canonicalTranslations("knowledgeBase", k2) {
		t.Error("same knowledge base translation compared unequal")
	}
}

func TestWorkspaceLanguages_Lifecycle(t *testing.T) {
	requireTerraformBinary(t)
	f, srv := newFakeI18n(t)
	cfg := func(langs string) string {
		return i18nProvider(srv.URL) + "resource \"acxd_workspace_languages\" \"w\" {\n  language_codes = " + langs + "\n}\n"
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// Invalid lists fail at plan time. First, because the post-test destroy uses the last config.
			{Config: cfg(`[]`), PlanOnly: true, ExpectError: regexp.MustCompile(`No languages`)},
			{Config: cfg(`["en-us"]`), PlanOnly: true, ExpectError: regexp.MustCompile(`Invalid language code`)},
			{Config: cfg(`["es-US", "en-US", "fr-CA"]`)},
			{Config: cfg(`["en-US", "es-US"]`), ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction("acxd_workspace_languages.w", plancheck.ResourceActionUpdate),
			}}},
			{ResourceName: "acxd_workspace_languages.w", ImportState: true, ImportStateId: "w", ImportStateVerify: true},
		},
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Join(f.languages, ",") != "en-US,es-US" {
		t.Errorf("destroy must leave the languages as they are; the workspace has %v", f.languages)
	}
}

func TestWorkspaceLanguages_WarnsWhenAMainLanguageIsLeftOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sdk/flows":
			writeJSON(w, http.StatusOK, map[string]any{"items": []any{
				map[string]any{"flowId": "greetFlow", "mainLanguageCode": "en-US"},
				map[string]any{"flowId": "bonjourFlow", "mainLanguageCode": "fr-CA"},
			}})
		default:
			writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		}
	}))
	t.Cleanup(srv.Close)
	c, err := client.New(client.Config{Endpoint: srv.URL, APIToken: "fake", WorkspaceID: "w"})
	if err != nil {
		t.Fatal(err)
	}
	var diags diag.Diagnostics
	mainLanguageWarnings(t.Context(), c, []string{"en-US", "es-US"}, &diags)
	if len(diags.Warnings()) != 1 || !strings.Contains(diags.Warnings()[0].Detail(), "fr-CA is the main language of flow bonjourFlow") {
		t.Errorf("want one warning naming bonjourFlow's fr-CA, got %v", diags)
	}
}

func TestTranslationDataSource_ReadsTheSourceTextAndAnEmptyLanguage(t *testing.T) {
	requireTerraformBinary(t)
	_, srv := newFakeI18n(t)
	cfg := i18nProvider(srv.URL) + `
data "acxd_translation" "src" {
  resource_type       = "flow"
  resource_identifier = "greetFlow"
  language_code       = "en-US"
}
data "acxd_translation" "fr" {
  resource_type       = "flow"
  resource_identifier = "greetFlow"
  language_code       = "fr-CA"
}
data "acxd_workspace_languages" "w" {}
`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrWith("data.acxd_translation.src", "translations_json", func(v string) error {
						if !strings.Contains(v, i18nNode) || !strings.Contains(v, i18nMsg) || !strings.Contains(v, "Hello.") {
							return fmt.Errorf("main language must return the flow's own text with its ids, got %s", v)
						}
						return nil
					}),
					resource.TestCheckResourceAttr("data.acxd_translation.src", "id", "flow/greetFlow/en-US"),
					resource.TestCheckResourceAttr("data.acxd_translation.fr", "translations_json", "{}"),
					resource.TestCheckResourceAttr("data.acxd_workspace_languages.w", "id", "w"),
					resource.TestCheckResourceAttr("data.acxd_workspace_languages.w", "language_codes.#", "2"),
					resource.TestCheckTypeSetElemAttr("data.acxd_workspace_languages.w", "language_codes.*", "es-US"),
				),
			},
			{
				Config: i18nProvider(srv.URL) + `
data "acxd_translation" "missing" {
  resource_type       = "flow"
  resource_identifier = "noSuchFlow"
  language_code       = "es-US"
}
`,
				ExpectError: regexp.MustCompile(`Translated resource not found`),
			},
		},
	})
}

// A resource's own text appears a moment after it is written (measured live: up to about 1.5 s after a
// flow is created). An empty main-language answer is retried; an empty answer in any other language is
// an ordinary result and is returned at once.
func TestTranslationDataSource_RetriesAnEmptyMainLanguageOnly(t *testing.T) {
	requireTerraformBinary(t)
	old := translationRetryUnit
	translationRetryUnit = time.Millisecond
	t.Cleanup(func() { translationRetryUnit = old })

	var mu sync.Mutex
	gets := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/sdk/flows/greetFlow":
			writeJSON(w, http.StatusOK, map[string]any{"flowId": "greetFlow", "mainLanguageCode": "en-US"})
		case r.Method == http.MethodGet && r.URL.Path == "/sdk/translations":
			lang := r.URL.Query().Get("languageCode")
			gets[lang]++
			content := map[string]any{}
			if lang == "en-US" && gets[lang] >= 3 { // empty twice, then the text
				content = map[string]any{i18nNode: map[string]any{i18nMsg: map[string]any{"text": "Hello."}}}
			}
			writeJSON(w, http.StatusOK, map[string]any{"translations": map[string]any{"flow": content}})
		default:
			writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
		}
	}))
	t.Cleanup(srv.Close)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: i18nProvider(srv.URL) + `
data "acxd_translation" "src" {
  resource_type       = "flow"
  resource_identifier = "greetFlow"
  language_code       = "en-US"
}
data "acxd_translation" "es" {
  resource_type       = "flow"
  resource_identifier = "greetFlow"
  language_code       = "es-US"
}
`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttrWith("data.acxd_translation.src", "translations_json", containsAll("Hello.")),
				resource.TestCheckResourceAttr("data.acxd_translation.es", "translations_json", "{}"),
			),
		}},
	})
	mu.Lock()
	defer mu.Unlock()
	// Each data source is read on plan and on apply. es-US must be one GET per read, never retried.
	if gets["es-US"] > 3 {
		t.Errorf("an empty es-US translation was retried: %d GETs", gets["es-US"])
	}
}
