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
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// An unrelated edit must not switch a modality's is_sensitive off, and a console change must show.
//
// `is_sensitive` was Optional only, and a read ignored the service's value while the configuration
// was silent. The service's PATCH replaces the whole `schema` object, so the next update, which sent
// a schema without `isSensitive`, stored false. Measured live 2026-12-02; this fake reproduces it.

type fakeModalities struct {
	mu      sync.Mutex
	objects map[string]map[string]any // "/sdk/modalities/<id>" -> stored body
}

func (f *fakeModalities) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	normalize := func(b map[string]any) {
		sch, _ := b["schema"].(map[string]any)
		if sch == nil {
			sch = map[string]any{}
			b["schema"] = sch
		}
		if _, ok := sch["isSensitive"]; !ok {
			sch["isSensitive"] = false // the service stores a missing isSensitive as false
		}
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/sdk/modalities":
		normalize(body)
		f.objects["/sdk/modalities/"+fmt.Sprint(body["modalityId"])] = body
		writeJSON(w, http.StatusCreated, body)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/sdk/modalities/"):
		b, ok := f.objects[r.URL.Path]
		if !ok {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, b)
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/sdk/modalities/"):
		b, ok := f.objects[r.URL.Path]
		if !ok {
			http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
			return
		}
		if sch, ok := body["schema"]; ok {
			b["schema"] = sch // replaced, not merged
		}
		normalize(b)
		writeJSON(w, http.StatusOK, b)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/sdk/modalities/"):
		delete(f.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, `{"message":"not found"}`, http.StatusNotFound)
	}
}

// schemaOf returns the stored schema object of a modality. The caller holds f.mu.
func (f *fakeModalities) schemaOf(id string) (map[string]any, error) {
	sch, ok := f.objects["/sdk/modalities/"+id]["schema"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("fake holds no schema object for modality %q", id)
	}
	return sch, nil
}

func (f *fakeModalities) setSensitive(t *testing.T, id string, v bool) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	sch, err := f.schemaOf(id)
	if err != nil {
		t.Fatal(err)
	}
	sch["isSensitive"] = v
}

func (f *fakeModalities) want(id string, v bool) resource.TestCheckFunc {
	return func(*terraform.State) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		sch, err := f.schemaOf(id)
		if err != nil {
			return err
		}
		got := sch["isSensitive"]
		if got != v {
			return fmt.Errorf("server isSensitive = %v, want %v", got, v)
		}
		return nil
	}
}

func modalityCfg(url, id, ws, desc, extra string) string {
	return woProviderBlock(url) + fmt.Sprintf(`
resource "acxd_modality" "t" {
  modality_id  = %q
  workspace_id = %q
  type         = "string"
  description  = %q
  %s
}`, id, ws, desc, extra)
}

func TestModalitySensitive_ConsoleChangeShowsAndSurvivesEdit(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeModalities{objects: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	const id = "zzprobeModSens"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: modalityCfg(srv.URL, id, "w1", "first", ""), Check: resource.TestCheckResourceAttr("acxd_modality.t", "is_sensitive", "false")},
			{PreConfig: func() { fake.setSensitive(t, id, true) }, Config: modalityCfg(srv.URL, id, "w1", "first", ""),
				Check: resource.TestCheckResourceAttr("acxd_modality.t", "is_sensitive", "true")},
			{Config: modalityCfg(srv.URL, id, "w1", "second", ""), Check: resource.ComposeAggregateTestCheckFunc(
				fake.want(id, true), resource.TestCheckResourceAttr("acxd_modality.t", "is_sensitive", "true"))},
			{Config: modalityCfg(srv.URL, id, "w1", "second", "is_sensitive = false"), Check: fake.want(id, false)},
		},
	})
}

func TestModalitySensitive_ReplaceRefusesToDropIt(t *testing.T) {
	requireTerraformBinary(t)
	fake := &fakeModalities{objects: map[string]map[string]any{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	const id = "zzprobeModReplace"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{Config: modalityCfg(srv.URL, id, "w1", "d", "")},
			{PreConfig: func() { fake.setSensitive(t, id, true) }, Config: modalityCfg(srv.URL, id, "w1", "d", ""),
				Check: resource.TestCheckResourceAttr("acxd_modality.t", "is_sensitive", "true")},
			{Config: modalityCfg(srv.URL, id, "w2", "d", ""), ExpectError: regexp.MustCompile(`Replacing this modality would turn is_sensitive off`)},
			{Config: modalityCfg(srv.URL, id, "w2", "d", "is_sensitive = true"), Check: fake.want(id, true)},
		},
	})
}

// Runs without a terraform binary, so CI keeps it.
func TestModalitySensitive_SchemaKeepsNonNullState(t *testing.T) {
	var resp fwresource.SchemaResponse
	(&modalityResource{}).Schema(context.Background(), fwresource.SchemaRequest{}, &resp)
	attr, ok := resp.Schema.Attributes["is_sensitive"].(schema.BoolAttribute)
	if !ok || !attr.Computed {
		t.Fatalf("is_sensitive must be an Optional+Computed BoolAttribute so a read can adopt the service's value")
	}
	want := fmt.Sprintf("%T", boolplanmodifier.UseNonNullStateForUnknown())
	for _, m := range attr.PlanModifiers {
		if fmt.Sprintf("%T", m) == want {
			return
		}
	}
	t.Fatalf("is_sensitive has no UseNonNullStateForUnknown plan modifier; an unrelated edit would send a schema without it and the service would store false")
}

func TestModalitySensitive_HydrateAdoptsServerValue(t *testing.T) {
	m := modalityModel{}
	m.hydrate(map[string]any{"schema": map[string]any{"type": "string", "isSensitive": true}})
	if !m.IsSensitive.ValueBool() {
		t.Fatalf("a read with the configuration silent must adopt isSensitive=true from the service, got %v", m.IsSensitive)
	}
}
