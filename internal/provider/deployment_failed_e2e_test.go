// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// A deployment that reaches the terminal "failed" status must fail the apply. It used to be
// written to state as "failed" while the apply reported success, because poll() returns the
// terminal status with a nil error and Create checked only the error. Found by the CSE security
// scan (SEC-7959011856E34B1D889C4F13F369D224).
//
// Runs the real Terraform CLI against a local fake of the deployments API, so it skips where no
// terraform binary is available (CI's unit-test job); see write_only_e2e_test.go.
func TestDeploymentFailedStatusFailsTheApply(t *testing.T) {
	requireTerraformBinary(t)
	for _, c := range []struct {
		status  string
		wantErr *regexp.Regexp
	}{
		{status: "failed", wantErr: regexp.MustCompile(`Deployment failed`)},
		{status: "deployed"},
	} {
		t.Run(c.status, func(t *testing.T) {
			var mu sync.Mutex
			deleted := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/sdk/applications/app1/deployments":
					writeJSON(w, http.StatusCreated, map[string]any{"deploymentId": "dep1"})
				case r.Method == http.MethodGet && r.URL.Path == "/sdk/applications/app1/deployments/dep1":
					if deleted {
						http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
						return
					}
					writeJSON(w, http.StatusOK, map[string]any{
						"deploymentId": "dep1", "deploymentStatus": c.status, "buildId": "build1",
						"environment": "development",
					})
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/sdk/applications/app1/deployments/"):
					deleted = true
					w.WriteHeader(http.StatusNoContent)
				default:
					http.Error(w, `{"message":"Missing Authentication Token"}`, http.StatusForbidden)
				}
			}))
			defer srv.Close()

			cfg := woProviderBlock(srv.URL) + `
resource "acxd_application_deployment" "t" {
  application_id = "app1"
  build_id       = "build1"
  environment    = "development"
}`
			step := resource.TestStep{Config: cfg, ExpectError: c.wantErr}
			if c.wantErr == nil {
				step.Check = resource.TestCheckResourceAttr("acxd_application_deployment.t", "status", "deployed")
			}
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    []resource.TestStep{step},
			})
		})
	}
}

// The same rule for live sync script builds: only BUILT is success. A FAILED build, or one still
// PENDING when the create timeout runs out, used to be written to state while the apply reported
// success. Found by the CSE security scan (SEC-54BADE3FBF0A465DAE6052AE82CCEBC5).
func TestLiveSyncScriptBuildNonBuiltStatusFailsTheApply(t *testing.T) {
	requireTerraformBinary(t)
	for _, c := range []struct {
		status, timeout string
		wantErr         *regexp.Regexp
	}{
		{status: "FAILED", wantErr: regexp.MustCompile(`ended in status FAILED, not BUILT`)},
		{status: "PENDING", timeout: "5s", wantErr: regexp.MustCompile(`ended in status PENDING, not BUILT`)},
		{status: "BUILT"},
	} {
		t.Run(c.status, func(t *testing.T) {
			var mu sync.Mutex
			deleted := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				const coll = "/sdk/live-sync-scripts/script1/builds"
				switch {
				case r.Method == http.MethodPost && r.URL.Path == coll:
					writeJSON(w, http.StatusCreated, map[string]any{"buildId": "b1", "status": "PENDING"})
				case r.Method == http.MethodGet && r.URL.Path == coll+"/b1":
					if deleted {
						http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
						return
					}
					writeJSON(w, http.StatusOK, map[string]any{"buildId": "b1", "status": c.status})
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, coll+"/"):
					deleted = true
					w.WriteHeader(http.StatusNoContent)
				default:
					http.Error(w, `{"message":"Missing Authentication Token"}`, http.StatusForbidden)
				}
			}))
			defer srv.Close()

			timeouts := ""
			if c.timeout != "" {
				timeouts = "\n  timeouts = { create = \"" + c.timeout + "\" }"
			}
			cfg := woProviderBlock(srv.URL) + `
resource "acxd_live_sync_script_build" "t" {
  live_sync_script_id = "script1"
  content_hash        = "h1"` + timeouts + `
}`
			step := resource.TestStep{Config: cfg, ExpectError: c.wantErr}
			if c.wantErr == nil {
				step.Check = resource.TestCheckResourceAttr("acxd_live_sync_script_build.t", "status", "BUILT")
			}
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    []resource.TestStep{step},
			})
		})
	}
}

// Knowledge base publications: a `failed` publication fails the apply with guidance, and a
// publication created WITHOUT a `version` converges. The service assigns a label (`v.1.0`) when
// none is sent; with `version` Optional-only, Read stored it, the next plan wanted it back to null,
// and RequiresReplace republished on every apply. Found by the live acceptance run on 2026-10-27.
func TestKBPublicationStatusAndServiceAssignedVersion(t *testing.T) {
	requireTerraformBinary(t)
	for _, c := range []struct {
		status  string
		wantErr *regexp.Regexp
	}{
		{status: "failed", wantErr: regexp.MustCompile(`(?s)Knowledge base publication failed.*main_language_code`)},
		// Still scheduled when the create timeout runs out: this used to be reported as success.
		{status: "scheduled", wantErr: regexp.MustCompile(`(?s)Knowledge base publication did not finish.*timeouts.create`)},
		{status: "published"},
	} {
		t.Run(c.status, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				const kb = "/sdk/knowledge-bases/kb1"
				switch {
				case r.Method == http.MethodPost && r.URL.Path == kb+"/publish":
					writeJSON(w, http.StatusCreated, map[string]any{"deploymentId": "pub1", "status": "scheduled"})
				case r.Method == http.MethodGet && r.URL.Path == kb+"/publications/pub1":
					writeJSON(w, http.StatusOK, map[string]any{
						"deploymentId": "pub1", "status": c.status, "version": "v.1.0",
					})
				default:
					http.Error(w, `{"message":"Missing Authentication Token"}`, http.StatusForbidden)
				}
			}))
			defer srv.Close()

			timeouts := ""
			if c.status == "scheduled" {
				timeouts = "\n  timeouts = { create = \"1s\" }"
			}
			cfg := woProviderBlock(srv.URL) + `
resource "acxd_knowledge_base_publication" "t" {
  knowledge_base_id = "kb1"
  content_hash      = "h1"` + timeouts + `
}`
			steps := []resource.TestStep{{Config: cfg, ExpectError: c.wantErr}}
			if c.wantErr == nil {
				steps[0].Check = resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("acxd_knowledge_base_publication.t", "status", "published"),
					resource.TestCheckResourceAttr("acxd_knowledge_base_publication.t", "version", "v.1.0"),
				)
				steps = append(steps, resource.TestStep{Config: cfg, PlanOnly: true})
			}
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    steps,
			})
		})
	}
}

// Live sync deployments: only `deployed` is success. One still `scheduled` when the wait runs out used
// to be written to state while the apply reported success, for create and for update alike. Found by
// the CSE security scan.
func TestLiveSyncDeploymentNonTerminalStatusFailsTheApply(t *testing.T) {
	requireTerraformBinary(t)
	saved := liveSyncDeploymentWait
	liveSyncDeploymentWait = 4 * time.Second // one poll, three seconds in
	t.Cleanup(func() { liveSyncDeploymentWait = saved })
	for _, c := range []struct {
		status  string
		wantErr *regexp.Regexp
	}{
		{status: "scheduled", wantErr: regexp.MustCompile(`(?s)did not finish.*still "scheduled"`)},
		{status: "failed", wantErr: regexp.MustCompile(`ended failed`)},
		{status: "deployed"},
	} {
		t.Run(c.status, func(t *testing.T) {
			const coll = "/sdk/live-sync-scripts/script1/deployments"
			var mu sync.Mutex
			deleted := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodPost && r.URL.Path == coll:
					writeJSON(w, http.StatusCreated, map[string]any{"deploymentId": "d1", "deploymentStatus": "scheduled"})
				case r.Method == http.MethodGet && r.URL.Path == coll+"/d1":
					if deleted {
						http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
						return
					}
					writeJSON(w, http.StatusOK, map[string]any{
						"deploymentId": "d1", "deploymentStatus": c.status, "buildIdentifier": "b1",
						"environment": "production", "languageCodes": []any{"en-US"}, "analyticsTags": []any{},
					})
				case r.Method == http.MethodDelete && r.URL.Path == coll+"/d1":
					deleted = true
					w.WriteHeader(http.StatusNoContent)
				default:
					http.Error(w, `{"message":"Missing Authentication Token"}`, http.StatusForbidden)
				}
			}))
			defer srv.Close()

			cfg := woProviderBlock(srv.URL) + `
resource "acxd_live_sync_script_deployment" "t" {
  live_sync_script_id = "script1"
  build_id            = "b1"
  environment         = "production"
  language_codes      = ["en-US"]
}`
			step := resource.TestStep{Config: cfg, ExpectError: c.wantErr}
			if c.wantErr == nil {
				step.Check = resource.TestCheckResourceAttr("acxd_live_sync_script_deployment.t", "status", "deployed")
			}
			resource.UnitTest(t, resource.TestCase{
				ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
				Steps:                    []resource.TestStep{step},
			})
		})
	}
}

// A DEPLOYMENT THAT ASKS FOR A LANGUAGE ITS BUILD LACKS IS REFUSED BEFORE IT IS SENT. Live (end-to-end
// translation test, 2026-12-18) the service accepts it and fails it with no reason. Create and update
// are both checked, and nothing is POSTed or PATCHed when the check fails.
func TestDeploymentRefusesLanguagesItsBuildLacks(t *testing.T) {
	requireTerraformBinary(t)
	var mu sync.Mutex
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/sdk/applications/app1/builds/build-en":
			writeJSON(w, http.StatusOK, map[string]any{"buildId": "build-en", "status": "BUILT",
				"languageSettings": []any{map[string]any{"languageCode": "en-US", "useLex3pAsr": false}}})
		case r.Method == http.MethodGet && r.URL.Path == "/sdk/applications/app1/builds/build-en-es":
			writeJSON(w, http.StatusOK, map[string]any{"buildId": "build-en-es", "status": "BUILT",
				"languageSettings": []any{map[string]any{"languageCode": "en-US"}, map[string]any{"languageCode": "es-US"}}})
		case r.Method == http.MethodPost && r.URL.Path == "/sdk/applications/app1/deployments":
			writes = append(writes, "POST")
			writeJSON(w, http.StatusCreated, map[string]any{"deploymentId": "dep1"})
		case r.Method == http.MethodPatch && r.URL.Path == "/sdk/applications/app1/deployments/dep1":
			writes = append(writes, "PATCH")
			writeJSON(w, http.StatusOK, map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/sdk/applications/app1/deployments/dep1":
			writeJSON(w, http.StatusOK, map[string]any{"deploymentId": "dep1", "deploymentStatus": "deployed",
				"buildId": "build-en-es", "environment": "production", "languageCodes": []any{"en-US", "es-US"}})
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, `{"message":"Missing Authentication Token"}`, http.StatusForbidden)
		}
	}))
	defer srv.Close()
	cfg := func(build string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "acxd_application_deployment" "t" {
  application_id = "app1"
  build_id       = %q
  environment    = "production"
  language_codes = ["en-US", "es-US"]
}`, build)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg("build-en"), ExpectError: regexp.MustCompile(`build build-en was built with only en-US`)},
			{Config: cfg("build-en-es"), Check: resource.TestCheckResourceAttr("acxd_application_deployment.t", "status", "deployed")},
			{Config: cfg("build-en"), ExpectError: regexp.MustCompile(`asks for es-US`)},
			{Config: cfg("build-en-es")},
		},
	})
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(writes, ",") != "POST" {
		t.Errorf("only the matching create may reach the service; writes sent: %v", writes)
	}
}
