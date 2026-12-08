// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// An unrelated edit must not switch a slot type's redaction off.
//
// `sensitive` is Optional+Computed. When the configuration omits it and anything else on the
// resource changes, the framework plans every computed attribute with a null config value as
// unknown, unless a plan modifier says to keep the state value. slotTypeModelRes.body() only skips
// `sensitive` when it is null, so an unknown one reaches the PATCH as ValueBool(), which is false.
//
// The case that matters is a slot type whose server value is true while the configuration is
// silent: redaction turned on in the console, or a slot type brought in by import. Read adopts the
// server's true into state, the next unrelated edit plans `sensitive` as unknown, and the PATCH
// sends false. Values captured into the slot then appear unredacted in transcripts and logs.
//
// This runs the real Terraform CLI against a local fake of the slot-type API: no live service, no
// credentials. It needs a `terraform` binary, like the write-only end-to-end tests.

type fakeSlotTypes struct {
	mu      sync.Mutex
	objects map[string]map[string]any // "/sdk/slot-types/<id>" -> stored body
	patches []string                  // raw PATCH bodies, in order
}

func (f *fakeSlotTypes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/sdk/slot-types":
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if _, ok := body["sensitive"]; !ok {
			body["sensitive"] = false // the service's default
		}
		f.objects["/sdk/slot-types/"+fmt.Sprint(body["slotTypeId"])] = body
		writeJSON(w, http.StatusCreated, body)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/sdk/slot-types/"):
		body, ok := f.objects[r.URL.Path]
		if !ok {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, body)
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/sdk/slot-types/"):
		body, ok := f.objects[r.URL.Path]
		if !ok {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		f.patches = append(f.patches, string(raw))
		var patch map[string]any
		_ = json.Unmarshal(raw, &patch)
		// The live service replaces `sensitive` rather than merging it: a PATCH without the field
		// stores false (TestAccSlotTypeSensitive_serviceSemantics, measured 2026-12-02).
		if _, ok := patch["sensitive"]; !ok {
			patch["sensitive"] = false
		}
		for k, v := range patch {
			body[k] = v
		}
		writeJSON(w, http.StatusOK, body)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/sdk/slot-types/"):
		delete(f.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
	}
}

// setSensitiveOnServer stands in for a console edit made outside Terraform.
func (f *fakeSlotTypes) setSensitiveOnServer(id string, v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects["/sdk/slot-types/"+id]["sensitive"] = v
}

func (f *fakeSlotTypes) serverSensitive(id string) resource.TestCheckFunc {
	return func(*terraform.State) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		got := f.objects["/sdk/slot-types/"+id]["sensitive"]
		if got != true {
			return fmt.Errorf("server-side sensitive = %v after an edit that did not touch it, want true; PATCH bodies sent: %v", got, f.patches)
		}
		return nil
	}
}

func TestSlotTypeSensitive_UnrelatedEditKeepsServerRedaction(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeSlotTypes{objects: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()

	const id = "zzprobeSensitive"
	cfg := func(description string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "acxd_slot_type" "t" {
  slot_type_id = %q
  description  = %q
  values       = [{ value = "alpha" }]
}`, id, description)
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: cfg("first"),
				Check:  resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "false"),
			},
			{
				// Redaction is switched on outside Terraform, and refresh adopts it.
				PreConfig: func() { fake.setSensitiveOnServer(id, true) },
				Config:    cfg("first"),
				Check:     resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "true"),
			},
			{
				// An edit to the description alone must leave redaction on.
				Config: cfg("second"),
				Check: resource.ComposeAggregateTestCheckFunc(
					fake.serverSensitive(id),
					resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "true"),
				),
			},
		},
	})
}

// The service model makes `sensitive` an optional Boolean with no default, so a read may leave it
// out, and import then leaves state null. The live service returned it on every read on 2026-12-02,
// so this guards a case the model allows rather than one seen. A plan
// modifier that copied that null into the plan made the next unrelated edit fail, because Update
// resolves it to false and Terraform rejects a result that differs from the plan.
func TestSlotTypeSensitive_ImportedWithoutSensitiveThenEdit(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeSlotTypes{objects: map[string]map[string]any{}}
	const id = "zzprobeNoSens"
	fake.objects["/sdk/slot-types/"+id] = map[string]any{
		"slotTypeId": id, "description": "first",
		"values": []any{map[string]any{"value": "alpha", "synonyms": []any{}}},
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := func(description string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
import {
  to = acxd_slot_type.t
  id = %q
}
resource "acxd_slot_type" "t" {
  slot_type_id = %q
  description  = %q
  values       = [{ value = "alpha" }]
}`, id, id, description)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg("first"), Check: resource.TestCheckNoResourceAttr("acxd_slot_type.t", "sensitive")},
			{Config: cfg("second"), Check: resource.TestCheckResourceAttr("acxd_slot_type.t", "description", "second")},
		},
	})
}

// Removing `sensitive = true` from the configuration keeps redaction on. Before this provider
// version it planned unknown and sent false. This pins the change, which the CHANGELOG states:
// turning redaction off takes an explicit `sensitive = false`.
func TestSlotTypeSensitive_RemovingTrueFromConfigKeepsIt(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeSlotTypes{objects: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	const id = "zzprobeRemoveSens"
	cfg := func(desc, extra string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "acxd_slot_type" "t" {
  slot_type_id = %q
  description  = %q
  values       = [{ value = "alpha" }]
  %s
}`, id, desc, extra)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg("d", "sensitive = true"), Check: resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "true")},
			// Removing the line alone plans no change.
			{Config: cfg("d", ""), PlanOnly: true},
			// Removing it alongside another edit leaves it on at the server.
			{Config: cfg("e", ""), Check: resource.ComposeAggregateTestCheckFunc(
				fake.serverSensitive(id),
				resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "true"),
			)},
			// An explicit false turns it off.
			{Config: cfg("e", "sensitive = false"), Check: resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "false")},
		},
	})
}

// A create with `sensitive` omitted leaves the key out of the request, so the service's default
// applies. It used to send false.
func TestSlotTypeSensitive_UnknownIsNotSent(t *testing.T) {
	m := slotTypeModelRes{}
	m.Sensitive = types.BoolUnknown()
	if _, ok := m.body()["sensitive"]; ok {
		t.Fatalf("request body carries sensitive for an unknown plan value: %v", m.body())
	}
}

// Import of a slot type the console made sensitive, config silent, then an unrelated edit.
func TestSlotTypeSensitive_ImportedSensitiveThenEdit(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeSlotTypes{objects: map[string]map[string]any{}}
	const id = "zzprobeImpSens"
	fake.objects["/sdk/slot-types/"+id] = map[string]any{
		"slotTypeId": id, "description": "first", "sensitive": true,
		"values": []any{map[string]any{"value": "alpha", "synonyms": []any{}}},
	}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := func(description string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
import {
  to = acxd_slot_type.t
  id = %q
}
resource "acxd_slot_type" "t" {
  slot_type_id = %q
  description  = %q
  values       = [{ value = "alpha" }]
}`, id, id, description)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg("first"), Check: resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "true")},
			{Config: cfg("second"), Check: resource.ComposeAggregateTestCheckFunc(
				fake.serverSensitive(id),
				resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "true"),
			)},
		},
	})
}

// `sensitive` from another resource's output on an update: config unknown, so the modifier must
// stand aside and the known apply-time value must be sent.
func TestSlotTypeSensitive_FromUnknownOnUpdate(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeSlotTypes{objects: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	const id = "zzprobeSensUnknown"
	cfg := func(desc, v string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "terraform_data" "src" { input = %s }
resource "acxd_slot_type" "t" {
  slot_type_id = %q
  description  = %q
  values       = [{ value = "alpha" }]
  sensitive    = terraform_data.src.output
}`, v, id, desc)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg("a", "false"), Check: resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "false")},
			{Config: cfg("a", "true"), Check: resource.ComposeAggregateTestCheckFunc(
				fake.serverSensitive(id),
				resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "true"),
			)},
		},
	})
}

// The plan modifier is the fix, and the end-to-end tests above need a terraform binary, which the
// CI test job does not install. This guard runs everywhere: it fails if the modifier is removed or
// swapped for UseStateForUnknown, which copies a null state into the plan.
func TestSlotTypeSensitive_SchemaKeepsNonNullState(t *testing.T) {
	var resp fwresource.SchemaResponse
	(&slotTypeResource{}).Schema(context.Background(), fwresource.SchemaRequest{}, &resp)
	attr, ok := resp.Schema.Attributes["sensitive"].(schema.BoolAttribute)
	if !ok {
		t.Fatalf("sensitive is not a BoolAttribute: %T", resp.Schema.Attributes["sensitive"])
	}
	want := fmt.Sprintf("%T", boolplanmodifier.UseNonNullStateForUnknown())
	for _, m := range attr.PlanModifiers {
		if fmt.Sprintf("%T", m) == want {
			return
		}
	}
	t.Fatalf("sensitive has no UseNonNullStateForUnknown plan modifier; an omitted value would plan unknown and an unrelated edit would turn redaction off")
}

// A replacement creates the slot type from configuration alone, so with `sensitive` omitted a
// sensitive slot type would come back unredacted. The plan must refuse it, and an explicit value
// must let it through with that value.
func TestSlotTypeSensitive_ReplaceRefusesToDropRedaction(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeSlotTypes{objects: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	const id = "zzprobeReplaceSens"
	cfg := func(ws, extra string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "acxd_slot_type" "t" {
  slot_type_id = %q
  workspace_id = %q
  values       = [{ value = "alpha" }]
  %s
}`, id, ws, extra)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg("w1", "")},
			{PreConfig: func() { fake.setSensitiveOnServer(id, true) }, Config: cfg("w1", ""),
				Check: resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "true")},
			{Config: cfg("w2", ""), ExpectError: regexp.MustCompile(`Replacing this slot type would turn its redaction off`)},
			{Config: cfg("w2", "sensitive = true"), Check: resource.ComposeAggregateTestCheckFunc(
				fake.serverSensitive(id),
				resource.TestCheckResourceAttr("acxd_slot_type.t", "sensitive", "true"),
			)},
		},
	})
}

// The guard must not fire when nothing is lost: a slot type that is not sensitive replaces freely.
func TestSlotTypeSensitive_ReplaceOfNonSensitiveIsAllowed(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeSlotTypes{objects: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := func(ws string) string {
		return woProviderBlock(srv.URL) + fmt.Sprintf(`
resource "acxd_slot_type" "t" {
  slot_type_id = "zzprobeReplaceOpen"
  workspace_id = %q
  values       = [{ value = "alpha" }]
}`, ws)
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: cfg("w1")},
			{Config: cfg("w2"), Check: resource.TestCheckResourceAttr("acxd_slot_type.t", "workspace_id", "w2")},
		},
	})
}
