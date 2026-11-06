// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// End-to-end proof that a write-only value reaches the API and never reaches Terraform state.
//
// Unit tests can show the provider reads `*_wo` from config and clears it from its own model, but
// the property that matters is Terraform's: nothing in plan or state. That needs the real
// Terraform CLI, so this runs the provider under terraform-plugin-testing against a local fake of
// the ACXD API (no live service, no credentials). The fake behaves like the real one where it
// matters: it never returns secretValue or header values on read.
//
// It needs a `terraform` binary (1.11 or later, for write-only arguments). CI's unit-test job has
// none, so the test skips there rather than downloading one; run it locally, or anywhere
// terraform is on PATH.

const (
	woSecretProbe1 = "wo-probe-secret-alpha"
	woSecretProbe2 = "wo-probe-secret-bravo"
	woHeaderProbe  = "wo-probe-header-charlie"
	woEnvProbe     = "wo-probe-header-delta"
)

func requireTerraformBinary(t *testing.T) {
	t.Helper()
	if os.Getenv("TF_ACC_TERRAFORM_PATH") != "" {
		return
	}
	if _, err := exec.LookPath("terraform"); err != nil {
		t.Skip("needs a terraform binary (1.11+) on PATH or in TF_ACC_TERRAFORM_PATH")
	}
}

// fakeACXD is an in-memory stand-in for the two collections under test. It records every request
// body it receives, so a test can assert what reached the API.
type fakeACXD struct {
	mu       sync.Mutex
	objects  map[string]map[string]any // object path -> stored body
	received []string                  // raw write bodies, in order
}

func newFakeACXD() *fakeACXD { return &fakeACXD{objects: map[string]map[string]any{}} }

func (f *fakeACXD) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	if len(raw) > 0 {
		f.received = append(f.received, string(raw))
	}
	idKey := map[string]string{"/sdk/secrets": "name", "/sdk/data-requests": "dataRequestId"}
	switch r.Method {
	case http.MethodPost:
		key, ok := idKey[r.URL.Path]
		if !ok {
			http.Error(w, `{"message":"Missing Authentication Token"}`, http.StatusForbidden)
			return
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if _, ok := body["isSensitive"]; !ok && r.URL.Path == "/sdk/secrets" {
			body["isSensitive"] = false
		}
		f.objects[r.URL.Path+"/"+fmt.Sprint(body[key])] = body
		writeJSON(w, http.StatusCreated, redactLikeACXD(body))
	case http.MethodGet:
		body, ok := f.objects[r.URL.Path]
		if !ok {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, redactLikeACXD(body))
	case http.MethodPatch:
		body, ok := f.objects[r.URL.Path]
		if !ok {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		var patch map[string]any
		_ = json.Unmarshal(raw, &patch)
		for k, v := range patch {
			body[k] = v
		}
		writeJSON(w, http.StatusOK, redactLikeACXD(body))
	case http.MethodDelete:
		delete(f.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}
}

// redactLikeACXD drops what the real API never returns: secretValue, and webhook header values.
func redactLikeACXD(in map[string]any) map[string]any {
	b, _ := json.Marshal(in)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	delete(out, "secretValue")
	if wh, ok := out["webhook"].(map[string]any); ok {
		stripHeaderValues(wh["headers"])
		if envs, ok := wh["environments"].(map[string]any); ok {
			for _, e := range envs {
				if em, ok := e.(map[string]any); ok {
					stripHeaderValues(em["headers"])
				}
			}
		}
	}
	return out
}

func stripHeaderValues(v any) {
	hs, _ := v.([]any)
	for _, h := range hs {
		if hm, ok := h.(map[string]any); ok {
			delete(hm, "value")
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeACXD) sawInWrites(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.received {
		if strings.Contains(b, s) {
			return true
		}
	}
	return false
}

func woProviderBlock(url string) string {
	return fmt.Sprintf(`provider "acxd" {
  endpoint     = %q
  api_token    = "fake-token-for-local-test"
  workspace_id = "w"
}
`, url)
}

// stateNeverContains fails if any attribute of any resource in state contains one of the values.
func stateNeverContains(values ...string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		for addr, rs := range s.RootModule().Resources {
			for k, v := range rs.Primary.Attributes {
				for _, want := range values {
					if strings.Contains(v, want) {
						return fmt.Errorf("write-only value leaked into state: %s.%s contains %q", addr, k, want)
					}
				}
			}
		}
		return nil
	}
}

func (f *fakeACXD) reached(values ...string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		for _, v := range values {
			if !f.sawInWrites(v) {
				return fmt.Errorf("write-only value %q never reached the API", v)
			}
		}
		return nil
	}
}

func TestWriteOnlySecret_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	fake := newFakeACXD()
	srv := httptest.NewServer(fake)
	defer srv.Close()

	cfg := func(value string, version int) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "acxd_secret" "t" {
  name             = "zzprobeWriteOnly"
  value_wo         = %q
  value_wo_version = %d
}`, value, version)
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg(woSecretProbe1, 1),
				Check: resource.ComposeAggregateTestCheckFunc(
					fake.reached(woSecretProbe1),
					stateNeverContains(woSecretProbe1),
					resource.TestCheckNoResourceAttr("acxd_secret.t", "value_wo"),
					resource.TestCheckNoResourceAttr("acxd_secret.t", "value"),
					resource.TestCheckResourceAttr("acxd_secret.t", "value_wo_version", "1"),
				),
			},
			// Documented behavior: a new write-only value alone is invisible to plan.
			{Config: cfg(woSecretProbe2, 1), PlanOnly: true},
			// Bumping the version is what sends it.
			{
				Config: cfg(woSecretProbe2, 2),
				Check: resource.ComposeAggregateTestCheckFunc(
					fake.reached(woSecretProbe2),
					stateNeverContains(woSecretProbe1, woSecretProbe2),
				),
			},
			{Config: cfg(woSecretProbe2, 2), PlanOnly: true},
		},
	})
}

func TestWriteOnlyWebhookHeaders_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	fake := newFakeACXD()
	srv := httptest.NewServer(fake)
	defer srv.Close()

	cfg := woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "acxd_data_request" "t" {
  data_request_id = "zzprobeWriteOnlyDR"
  type            = "object"
  webhook = {
    implementation = "external"
    method         = "POST"
    url            = "https://example.com/webhook/"
    headers = [{ key = "x-shared-secret", value_wo = %q, value_wo_version = 1 }]
    environments = {
      production  = { url = "https://example.com/webhook/", headers = [{ key = "x-env-secret", value_wo = %q, value_wo_version = 1 }] }
      development = { url = "https://example.com/webhook/" }
    }
  }
  response_schema = jsonencode({ type = "object", properties = { ok = { type = "boolean" } } })
}`, woHeaderProbe, woEnvProbe)

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					fake.reached(woHeaderProbe, woEnvProbe),
					stateNeverContains(woHeaderProbe, woEnvProbe),
					resource.TestCheckResourceAttr("acxd_data_request.t", "webhook.headers.0.key", "x-shared-secret"),
					resource.TestCheckNoResourceAttr("acxd_data_request.t", "webhook.headers.0.value_wo"),
				),
			},
			{Config: cfg, PlanOnly: true},
		},
	})
}
