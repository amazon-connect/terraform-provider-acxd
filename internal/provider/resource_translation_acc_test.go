// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

func zzTranslationConfig(flowText string) string {
	return fmt.Sprintf(`
resource "acxd_flow" "f" {
  flow_id            = "zzprobeAccTrFlow"
  main_language_code = "en-US"
  untrained          = true
  nodes_json = jsonencode({
    "9f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f" = {
      nodeId     = "9f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f"
      type       = "start"
      childNodes = [{ nodeId = "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", conditions = [] }]
    }
    "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d" = {
      nodeId     = "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
      type       = "basic"
      childNodes = [{ conditions = [] }]
      messages = [{ messageId = "5c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e6f", type = "text", body = "Hello there." }]
    }
  })
}

resource "acxd_translation" "flow_es" {
  resource_type       = "flow"
  resource_identifier = acxd_flow.f.flow_id
  language_code       = "es-US"
  translations_json = jsonencode({
    "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d" = { "5c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e6f" = { text = %q } }
  })
  lifecycle { replace_triggered_by = [acxd_flow.f] }
}

resource "acxd_live_sync_script" "j" {
  name               = "zzprobe acc translation"
  description        = "zzprobe"
  main_language_code = "en-US"
  language_codes     = ["en-US"]
  steps = [
    { step_id = "9f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f", name = "greet", body = "Hello from the script.", action = "end" },
  ]
}

resource "acxd_translation" "journey_es" {
  resource_type       = "journey"
  resource_identifier = acxd_live_sync_script.j.id
  language_code       = "es-US"
  translations_json   = jsonencode([{ stepId = "9f1c2d3e-4a5b-4c6d-8e9f-0a1b2c3d4e5f", body = "Hola desde el guion." }])
  lifecycle { replace_triggered_by = [acxd_live_sync_script.j] }
}

resource "acxd_knowledge_base" "kb" {
  name               = "zzprobeAccTrKB"
  type               = "articles"
  main_language_code = "en-US"
  language_codes     = ["en-US"]
}

resource "acxd_knowledge_base_article" "a" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "What are your hours?"
  responses         = ["We are open nine to five."]
}

resource "acxd_translation" "kb_es" {
  resource_type       = "knowledgeBase"
  resource_identifier = acxd_knowledge_base.kb.id
  language_code       = "es-US"
  translations_json = jsonencode([{
    articleId = acxd_knowledge_base_article.a.id
    question  = { text = "¿Cuál es su horario?" }
    responses = [{ type = "text", body = "Abrimos de nueve a cinco." }]
  }])
  lifecycle { replace_triggered_by = [acxd_knowledge_base.kb] }
}

# main_language_code is omitted, so the slot type is created with en-US: without a main language the
# service fails every translation write for it.
resource "acxd_slot_type" "s" {
  slot_type_id = "zzprobeAccTrSlot"
  values = [
    { value = "Auto", value_id = "zzprobeAccTrAuto", synonyms = ["car"] },
  ]
}

resource "acxd_translation" "slot_es" {
  resource_type       = "slotType"
  resource_identifier = acxd_slot_type.s.slot_type_id
  language_code       = "es-US"
  translations_json   = jsonencode([{ valueId = "zzprobeAccTrAuto", value = "Coche", synonyms = ["carro"] }])
  lifecycle { replace_triggered_by = [acxd_slot_type.s] }
}

# The data source in the main language returns the flow's own text, and in es-US what the resource wrote.
data "acxd_translation" "flow_source" {
  resource_type       = "flow"
  resource_identifier = acxd_flow.f.flow_id
  language_code       = "en-US"
}

data "acxd_translation" "flow_es_read" {
  resource_type       = "flow"
  resource_identifier = acxd_translation.flow_es.resource_identifier
  language_code       = acxd_translation.flow_es.language_code
  depends_on          = [acxd_translation.flow_es]
}
`, flowText)
}

// The slot type translation works because acxd_slot_type now defaults main_language_code to en-US: the
// service fails every translation write for a slot type stored without a main language (measured
// 2026-12-18; fixed by setting one, measured 2026-12-20).

// translationText reads one translation straight from the service, bypassing the provider, so a
// passing step proves what the service holds rather than what the provider believes.
func translationText(rtype, ident, lang string) (string, int, error) {
	c, err := accClient()
	if err != nil {
		return "", 0, err
	}
	q := url.Values{"resourceType": {rtype}, "resourceIdentifier": {ident}, "languageCode": {lang}}.Encode()
	res, err := c.Do(context.Background(), "GET", "/sdk/translations?"+q, nil)
	if err != nil {
		status := 0
		if res != nil {
			status = res.Status
		}
		return "", status, err
	}
	t, _ := res.Body["translations"].(map[string]any)
	return canonicalTranslations(rtype, t[rtype]), res.Status, nil
}

func expectTranslationContains(name string, want ...string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[name]
		if !ok {
			return fmt.Errorf("%s not in state", name)
		}
		a := rs.Primary.Attributes
		got, _, err := translationText(a["resource_type"], a["resource_identifier"], a["language_code"])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		for _, w := range want {
			if !strings.Contains(got, w) {
				return fmt.Errorf("%s: the service holds %s, which lacks %q", name, got, w)
			}
		}
		return nil
	}
}

// translationsCleared is the destroy check the probe table leaves to this test: a destroyed
// translation reads back empty, or its resource is gone and the service answers 404.
func translationsCleared(s *terraform.State) error {
	for name, rs := range s.RootModule().Resources {
		// A data source reads text this test did not write: the flow's own, which goes with the flow, a
		// moment after it.
		if rs.Type != "acxd_translation" || strings.HasPrefix(name, "data.") {
			continue
		}
		a := rs.Primary.Attributes
		got, status, err := translationText(a["resource_type"], a["resource_identifier"], a["language_code"])
		if err != nil && status == 404 {
			continue
		}
		if err != nil {
			return err
		}
		if got != "{}" && got != "[]" {
			return fmt.Errorf("translation %s survived destroy: %s", rs.Primary.ID, got)
		}
	}
	return nil
}

func TestAccTranslation(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy: func(s *terraform.State) error {
			if err := translationsCleared(s); err != nil {
				return err
			}
			return testAccCheckDestroyed(t)(s)
		},
		Steps: []resource.TestStep{
			{
				Config: zzTranslationConfig("Hola."),
				Check: resource.ComposeAggregateTestCheckFunc(
					expectTranslationContains("acxd_translation.flow_es", "Hola."),
					expectTranslationContains("acxd_translation.journey_es", "Hola desde el guion."),
					expectTranslationContains("acxd_translation.kb_es", "Abrimos de nueve a cinco."),
					expectTranslationContains("acxd_translation.slot_es", "Coche"),
					resource.TestCheckResourceAttr("acxd_slot_type.s", "main_language_code", "en-US"),
					resource.TestCheckResourceAttrWith("data.acxd_translation.flow_source", "translations_json", containsAll("Hello there.", "5c3d4e5f-6a7b-4c8d-9e0f-1a2b3c4d5e6f")),
					resource.TestCheckResourceAttrWith("data.acxd_translation.flow_es_read", "translations_json", containsAll("Hola.")),
				),
			},
			{
				Config: zzTranslationConfig("Hola de nuevo."),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("acxd_translation.flow_es", plancheck.ResourceActionUpdate),
					plancheck.ExpectResourceAction("acxd_flow.f", plancheck.ResourceActionNoop),
				}},
				Check: expectTranslationContains("acxd_translation.flow_es", "Hola de nuevo."),
			},
			{
				ResourceName:            "acxd_translation.flow_es",
				ImportState:             true,
				ImportStateId:           "flow/zzprobeAccTrFlow/es-US",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"translations_json"},
			},
		},
	})
}

// TestAccWorkspaceLanguages runs against the shared sandbox workspace, because acxd_workspace has
// no acceptance test on purpose (the collection holds colleagues' tenancies). It adds one language
// and then applies the ORIGINAL list again, and a cleanup restores the original even if a step
// fails, so the workspace ends exactly as it started.
func TestAccWorkspaceLanguages(t *testing.T) {
	skipUnlessAcc(t)
	testAccPreCheck(t)
	c, err := accClient()
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.Do(t.Context(), "GET", "/sdk/languages", nil)
	if err != nil {
		t.Fatalf("read the workspace languages first: %v", err)
	}
	var original []string
	for _, x := range res.Body["languageCodes"].([]any) {
		original = append(original, x.(string))
	}
	sort.Strings(original)
	t.Cleanup(func() {
		if _, err := c.Do(context.Background(), "PUT", "/sdk/languages", map[string]any{"languageCodes": original}); err != nil {
			t.Errorf("could not restore the workspace languages to %v: %v", original, err)
		}
	})
	extra := "es-US"
	if slices.Contains(original, extra) {
		extra = "fr-CA"
	}
	hcl := func(codes []string) string {
		quoted := make([]string, len(codes))
		for i, c := range codes {
			quoted[i] = fmt.Sprintf("%q", c)
		}
		return "resource \"acxd_workspace_languages\" \"w\" {\n  language_codes = [" + strings.Join(quoted, ", ") + "]\n}\n" +
			"data \"acxd_workspace_languages\" \"read\" {\n  depends_on = [acxd_workspace_languages.w]\n}\n"
	}
	languagesAre := func(want []string) resource.TestCheckFunc {
		return func(*terraform.State) error {
			res, err := c.Do(context.Background(), "GET", "/sdk/languages", nil)
			if err != nil {
				return err
			}
			var got []string
			for _, x := range res.Body["languageCodes"].([]any) {
				got = append(got, x.(string))
			}
			sort.Strings(got)
			w := append([]string(nil), want...)
			sort.Strings(w)
			if strings.Join(got, ",") != strings.Join(w, ",") {
				return fmt.Errorf("the service holds %v, want %v", got, w)
			}
			return nil
		}
	}
	added := append(append([]string(nil), original...), extra)
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: hcl(added), Check: resource.ComposeAggregateTestCheckFunc(
				languagesAre(added),
				resource.TestCheckResourceAttr("data.acxd_workspace_languages.read", "language_codes.#", fmt.Sprint(len(added))),
				resource.TestCheckTypeSetElemAttr("data.acxd_workspace_languages.read", "language_codes.*", extra),
			)},
			{
				ResourceName: "acxd_workspace_languages.w",
				ImportState:  true,
				ImportStateIdFunc: func(s *terraform.State) (string, error) {
					return s.RootModule().Resources["acxd_workspace_languages.w"].Primary.ID, nil
				},
				ImportStateVerify: true,
			},
			{Config: hcl(original), Check: languagesAre(original)},
		},
	})
}

func containsAll(want ...string) resource.CheckResourceAttrWithFunc {
	return func(v string) error {
		for _, w := range want {
			if !strings.Contains(v, w) {
				return fmt.Errorf("%q does not contain %q", v, w)
			}
		}
		return nil
	}
}
