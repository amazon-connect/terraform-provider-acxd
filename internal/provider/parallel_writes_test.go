// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// Terraform writes independent resources ten at a time, and the service does not take overlapping
// writes of one type: it refuses one with a 409, and for context variables it answers 2xx and loses
// one. Both tests below create, update and destroy several of each type at Terraform's default
// parallelism and rely on the test framework's empty-plan check after each step, which is what
// catches a lost write. The live twin is TestAccParallelWrites; this one runs against a fake that
// collides the way the service was measured to on 2027-01-01.

// Letters, because the service refuses a digit in a context variable's name.
func parallelWritesConfig(value string) string {
	return fmt.Sprintf(`
resource "acxd_analytics_tag" "t" {
  count       = 12
  name        = "zzprobeParallel${substr("abcdefghijkl", count.index, 1)}"
  type        = "neutral"
  description = %[1]q
}
resource "acxd_context_variable" "t" {
  count                          = 12
  name                           = "zzprobeParallel${substr("abcdefghijkl", count.index, 1)}"
  disallow_external_modification = %[2]t
}
resource "acxd_guardrail" "t" {
  count       = 6
  name        = "zzprobeParallel${substr("abcdefghijkl", count.index, 1)}"
  description = %[1]q
  trigger     = "output"
  rules       = [{ name = "r1", detection = { method = "keyword", keywords = ["zz"] }, enforcement = { action = "flag" } }]
}
resource "acxd_secret" "t" {
  count       = 6
  name        = "zzprobeParallel${substr("abcdefghijkl", count.index, 1)}"
  value       = "not-a-secret"
  description = %[1]q
}
resource "acxd_knowledge_base" "t" {
  count              = 6
  name               = "zzprobeParallel${substr("abcdefghijkl", count.index, 1)}"
  description        = %[1]q
  type               = "articles"
  main_language_code = "en-US"
  language_codes     = ["en-US"]
}
`, value, value == "after")
}

func parallelWritesSteps(config func(string) string) []resource.TestStep {
	return []resource.TestStep{
		{Config: config(parallelWritesConfig("before"))},
		{Config: config(parallelWritesConfig("after"))},
	}
}

// collidingAPI is fakeObjects with the service's two ways of handling overlapping writes of one type.
type collidingAPI struct {
	fakeObjects
	flight  sync.Mutex
	writing map[string]int
	refused int
}

func (f *collidingAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		f.fakeObjects.ServeHTTP(w, r)
		return
	}
	prefix := strings.Join(strings.Split(r.URL.Path, "/")[:3], "/")
	f.flight.Lock()
	overlaps := f.writing[prefix] > 0
	loses := prefix == "/sdk/context-variables"
	if overlaps && !loses {
		f.refused++
		f.flight.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"__type": "ConflictException", "message": "The item was modified concurrently; please retry."})
		return
	}
	f.writing[prefix]++
	f.flight.Unlock()
	before := f.swap(prefix, nil)
	time.Sleep(15 * time.Millisecond)
	if loses { // write back what was read before the wait, plus this request's own change
		f.swap(prefix, before)
	}
	f.fakeObjects.ServeHTTP(w, r)
	f.flight.Lock()
	f.writing[prefix]--
	f.flight.Unlock()
}

// swap replaces the collection's objects with a copy of with, unless that is nil, and returns a copy
// of what it holds.
func (f *collidingAPI) swap(prefix string, with map[string]map[string]any) map[string]map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if with != nil {
		maps.DeleteFunc(f.objects, func(p string, _ map[string]any) bool { return strings.HasPrefix(p, prefix+"/") })
		for p, o := range with {
			f.objects[p] = maps.Clone(o)
		}
	}
	held := map[string]map[string]any{}
	for p, o := range f.objects {
		if strings.HasPrefix(p, prefix+"/") {
			held[p] = maps.Clone(o)
		}
	}
	return held
}

func TestParallelWrites_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	fake := &collidingAPI{fakeObjects: fakeObjects{objects: map[string]map[string]any{}}, writing: map[string]int{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps:                    parallelWritesSteps(func(c string) string { return woProviderBlock(srv.URL) + c }),
	})
	if fake.refused == 0 {
		t.Error("the fake never refused a write, so the retry was not exercised")
	}
	if len(fake.objects) > 0 {
		t.Errorf("%d objects outlived the destroy", len(fake.objects))
	}
}
