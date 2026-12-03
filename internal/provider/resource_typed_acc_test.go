// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Acceptance tests for the five typed resources that replaced the fields_json passthrough,
// plus the three Phase-1 additions. None of these had ever made a live API call — their
// request bodies were derived from the Smithy model and flagged "best-effort". These tests
// exist to settle that: either the body is right, or we learn the exact error.
//
// Every fixture is named zzprobe* and is created and destroyed by the test, so nothing
// touches the live example-insurance agent. Run with:
//
//	TF_ACC=1 ACXD_SDK_API_TOKEN=… ACXD_WORKSPACE_ID=… go test ./internal/provider/ -run TestAccTyped
//
// Each test does the same three things that caught real bugs in the flow test: create,
// import round-trip, and then assert the NEXT plan is empty (a resource whose Read does not
// agree with its Create produces a permanent diff, which is the failure mode that matters).
// CheckDestroy adds the fourth: the record is really gone from the service afterwards, not
// just from state (see acc_destroy_test.go).

func TestAccTypedAnalyticsTag(t *testing.T) {
	skipUnlessAcc(t)
	const name = "zzprobeAccTag"
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		// analytics-tags has no GET-by-id route, so this check is a LIST-and-filter.
		CheckDestroy: testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: `resource "acxd_analytics_tag" "t" {
  name        = "` + name + `"
  type        = "positive"
  description = "acceptance probe"
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_analytics_tag.t", "name", name),
					resource.TestCheckResourceAttr("acxd_analytics_tag.t", "type", "positive"),
					resource.TestCheckResourceAttr("acxd_analytics_tag.t", "id", name),
				),
			},
			{
				ResourceName:      "acxd_analytics_tag.t",
				ImportState:       true,
				ImportStateId:     name,
				ImportStateVerify: true,
				// These resources are keyed by `name`, not by a server-assigned `id`, so
				// the verifier has to be told which attribute is the identifier.
				ImportStateVerifyIdentifierAttribute: "name",
			},
			{
				// The convergence check: Read must agree with Create.
				Config: `resource "acxd_analytics_tag" "t" {
  name        = "` + name + `"
  type        = "positive"
  description = "acceptance probe"
}`,
				PlanOnly: true,
			},
		},
	})
}

func TestAccTypedModality(t *testing.T) {
	skipUnlessAcc(t)
	const id = "zzprobeAccModality"
	cfg := `resource "acxd_modality" "t" {
  modality_id     = "` + id + `"
  type            = "object"
  description     = "acceptance probe"
  properties_json = jsonencode({ title = { type = "string" } })
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_modality.t", "modality_id", id),
					resource.TestCheckResourceAttr("acxd_modality.t", "type", "object"),
				),
			},
			{
				ResourceName:                         "acxd_modality.t",
				ImportState:                          true,
				ImportStateId:                        id,
				ImportStateVerify:                    true,
				ImportStateVerifyIdentifierAttribute: "modality_id",
				// properties_json round-trips through the SDK's own serializer, which
				// reorders keys — the same reason the flow test ignores nodes_json.
				// Equivalence is enforced by the empty-plan step below instead.
				ImportStateVerifyIgnore: []string{"properties_json"},
			},
			{Config: cfg, PlanOnly: true},
		},
	})
}

func TestAccTypedGuardrail(t *testing.T) {
	skipUnlessAcc(t)
	const name = "zzprobeAccGuardrail"
	cfg := `resource "acxd_guardrail" "t" {
  name        = "` + name + `"
  trigger     = "output"
  description = "acceptance probe"
  active      = false

  rules = [{
    name        = "mask-emails"
    description = "probe rule"
    active      = true
    detection = {
      method  = "regex"
      pattern = "[a-z]+@[a-z]+\\.com"
    }
    enforcement = {
      action = "mask"
    }
  }]
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_guardrail.t", "name", name),
					resource.TestCheckResourceAttr("acxd_guardrail.t", "trigger", "output"),
					resource.TestCheckResourceAttr("acxd_guardrail.t", "rules.#", "1"),
					resource.TestCheckResourceAttr("acxd_guardrail.t", "rules.0.detection.method", "regex"),
					resource.TestCheckResourceAttr("acxd_guardrail.t", "rules.0.enforcement.action", "mask"),
				),
			},
			{Config: cfg, PlanOnly: true},
			// IMPORT, added after an audit found only 8 of 17 resource types had an import step.
			// Import is this provider's most defect-prone path — three separate bugs so far
			// (analytics_tag returned only its name, programmatic_user lost its union variant,
			// role dropped every permission) — and all three were invisible until something
			// imported the resource and re-planned it.
			{
				ResourceName:      "acxd_guardrail.t",
				ImportState:       true,
				ImportStateVerify: true,
			},
		},
	})
}

// TestAccGuardrail_behaviorKept asks the SERVICE what it kept for behavior_json, because the attribute
// is config-authoritative JSON: state always matches the config, so only a read-back of the guardrail
// shows whether the service took it. Up to 1.1.0 the documented shape was rejected outright.
func TestAccGuardrail_behaviorKept(t *testing.T) {
	skipUnlessAcc(t)
	const name = "zzprobeAccGuardrailBehavior"
	const message = "zzprobe: I cannot give legal advice."
	cfg := `resource "acxd_guardrail" "t" {
  name    = "` + name + `"
  trigger = "output"
  active  = false

  rules = [{
    name = "no-legal-advice"
    detection = {
      method   = "keyword"
      keywords = ["zzprobelawsuit"]
    }
    enforcement = {
      action        = "modify"
      behavior_json = jsonencode({ message = "` + message + `" })
    }
  }]
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			// The shape documented up to 1.1.0 stops at plan time, before anything reaches the service.
			{
				Config: strings.Replace(cfg, `jsonencode({ message = "`+message+`" })`,
					`jsonencode({ modifyBehavior = { message = "`+message+`" } })`, 1),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`behavior_json is wrapped in modifyBehavior`),
			},
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_guardrail.t", "rules.0.enforcement.action", "modify"),
					testAccCheckServerGuardrailBehavior("acxd_guardrail.t", "message", message),
				),
			},
			{Config: cfg, PlanOnly: true},
		},
	})
}

// TestAccGuardrail_conditionalKept covers SDK v0.6.0 conditional detection against the service: it
// keeps the conditions exactly as sent, an edit replaces them, a re-plan is empty, and import reads
// them back.
func TestAccGuardrail_conditionalKept(t *testing.T) {
	skipUnlessAcc(t)
	const name = "zzprobeAccGuardrailConditional"
	cfg := func(channel string) string {
		return `resource "acxd_guardrail" "t" {
  name    = "` + name + `"
  trigger = "input"
  active  = false

  rules = [{
    name   = "voice-only"
    active = true # the service reports true when unset, which import then picks up (see TestAccTypedGuardrail)
    detection = {
      method = "conditional"
      conditions_json = jsonencode({
        operator = "or"
        items = [{
          operator   = "and"
          conditions = [{ left = { type = "system", name = "channel" }, operator = "eq", right = { type = "constant", value = "` + channel + `" } }]
        }]
      })
    }
    enforcement = { action = "flag" }
  }]
}`
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: cfg("voice"), Check: testAccCheckServerGuardrailCondition("acxd_guardrail.t", "voice")},
			{Config: cfg("voice"), PlanOnly: true},
			{Config: cfg("chat"), Check: testAccCheckServerGuardrailCondition("acxd_guardrail.t", "chat")},
			{ResourceName: "acxd_guardrail.t", ImportState: true, ImportStateVerify: true},
		},
	})
}

// testAccCheckServerGuardrailCondition reads the guardrail from the service and checks the first
// condition's right-hand value.
func testAccCheckServerGuardrailCondition(addr, want string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[addr]
		if !ok {
			return fmt.Errorf("%s is not in state", addr)
		}
		c, err := accClient()
		if err != nil {
			return err
		}
		res, err := c.Do(context.Background(), "GET", "/sdk/guardrails/"+rs.Primary.ID, nil)
		if err != nil {
			return fmt.Errorf("reading %s back from the service: %w", rs.Primary.ID, err)
		}
		b, _ := json.Marshal(res.Body["rules"])
		var rules []struct {
			Detection struct {
				Method     string `json:"method"`
				Conditions struct {
					Items []struct {
						Conditions []struct {
							Right struct {
								Value any `json:"value"`
							} `json:"right"`
						} `json:"conditions"`
					} `json:"items"`
				} `json:"conditions"`
			} `json:"detection"`
		}
		if err := json.Unmarshal(b, &rules); err != nil || len(rules) == 0 {
			return fmt.Errorf("unexpected rules from the service: %s", b)
		}
		d := rules[0].Detection
		if d.Method != "conditional" || len(d.Conditions.Items) == 0 || len(d.Conditions.Items[0].Conditions) == 0 ||
			d.Conditions.Items[0].Conditions[0].Right.Value != want {
			return fmt.Errorf("the service kept detection %s; want a conditional rule matching %q", b, want)
		}
		return nil
	}
}

// testAccCheckServerGuardrailBehavior reads the guardrail back from the service and checks the first
// rule's enforcement.behavior[field].
func testAccCheckServerGuardrailBehavior(addr, field, want string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[addr]
		if !ok {
			return fmt.Errorf("%s is not in state", addr)
		}
		c, err := accClient()
		if err != nil {
			return err
		}
		res, err := c.Do(context.Background(), "GET", "/sdk/guardrails/"+rs.Primary.ID, nil)
		if err != nil {
			return fmt.Errorf("reading %s back from the service: %w", rs.Primary.ID, err)
		}
		rules, _ := res.Body["rules"].([]any)
		if len(rules) == 0 {
			return fmt.Errorf("the service reports no rules for %s", rs.Primary.ID)
		}
		rule, _ := rules[0].(map[string]any)
		enf, _ := rule["enforcement"].(map[string]any)
		behavior, _ := enf["behavior"].(map[string]any)
		if got, _ := behavior[field].(string); got != want {
			return fmt.Errorf("the service kept behavior %v; want %s = %q", behavior, field, want)
		}
		return nil
	}
}

func TestAccTypedSecret(t *testing.T) {
	skipUnlessAcc(t)
	const name = "zzprobeAccSecret"
	// A throwaway value. Real secrets never belong in a test fixture, and this one is
	// deleted by the test's own destroy step.
	cfg := `resource "acxd_secret" "t" {
  name        = "` + name + `"
  value       = "not-a-real-secret-acceptance-probe"
  description = "acceptance probe"
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		// Existence only: the API never returns secretValue, so there is nothing else a
		// destroy check could look at.
		CheckDestroy: testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_secret.t", "name", name),
					resource.TestCheckResourceAttr("acxd_secret.t", "value", "not-a-real-secret-acceptance-probe"),
				),
			},
			// No ImportState step: the API never returns secretValue, so an imported secret
			// necessarily has a null value and ImportStateVerify could not pass. That is a
			// documented API property, not a provider defect (see resource_secret.go).
			{Config: cfg, PlanOnly: true},
		},
	})
}

// TestAccTypedContextVariable exercises the renamed collection. This was skipped while every
// `context-attributes` route returned 403 — which turned out to be a rename to
// `context-variables`, not an outage, so the skip is gone and this now runs for real.
func TestAccTypedContextVariable(t *testing.T) {
	skipUnlessAcc(t)
	const name = "zzprobeAccCtxVar"
	cfg := `resource "acxd_context_variable" "t" {
  name        = "` + name + `"
  schema_json = jsonencode({ type = "string" })
}`
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		// Also a LIST-and-filter check: GetContextVariable by name is 403 on this collection.
		CheckDestroy: testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: cfg, Check: resource.TestCheckResourceAttr("acxd_context_variable.t", "name", name)},
			// This import step IS the LIST-fallback test. `GET /sdk/context-variables/{name}`
			// answers 403 "Missing Authentication Token" — an unmatched route, re-measured on
			// the service — so there is no GET-by-id to hydrate from and a successful
			// ImportStateVerify here proves the paginated LIST path filled the state instead.
			{ResourceName: "acxd_context_variable.t", ImportState: true, ImportStateId: name,
				ImportStateVerify: true, ImportStateVerifyIdentifierAttribute: "name"},
			{Config: cfg, PlanOnly: true},
		},
	})
}
