// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"sort"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/resource"
)

// resourcesWithoutDataSource lists the resource types that predate the rule that every resource ships
// with a data source of the same name (owner's decision, 2026-12-18). The list may only shrink: a new
// resource type needs its data source in the same change, and an entry here that gains one must be
// removed, which this test enforces too.
var resourcesWithoutDataSource = map[string]string{
	"acxd_application_build":           "predates the rule; builds are read through data.acxd_application_build_diff and data.acxd_application",
	"acxd_application_deployment":      "predates the rule",
	"acxd_knowledge_base_article":      "predates the rule; articles are read through data.acxd_translation (knowledgeBase, main language)",
	"acxd_knowledge_base_document":     "predates the rule",
	"acxd_knowledge_base_publication":  "predates the rule",
	"acxd_live_sync_script_build":      "predates the rule",
	"acxd_live_sync_script_deployment": "predates the rule",
}

// EVERY NEW RESOURCE SHIPS WITH ITS DATA SOURCE. acxd_translation and acxd_workspace_languages first
// went up without one, and the owner asked for them "for the sake of completeness". A data source is
// how a configuration that does not own something reads it, which is most of what another team needs.
func TestEveryResourceHasADataSource(t *testing.T) {
	p := New("test")()
	dataSources := map[string]bool{}
	for _, f := range p.DataSources(t.Context()) {
		var md datasource.MetadataResponse
		f().Metadata(t.Context(), datasource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		dataSources[md.TypeName] = true
	}
	resources := map[string]bool{}
	var missing []string
	for _, f := range p.Resources(t.Context()) {
		var md resource.MetadataResponse
		f().Metadata(t.Context(), resource.MetadataRequest{ProviderTypeName: "acxd"}, &md)
		resources[md.TypeName] = true
		_, exempt := resourcesWithoutDataSource[md.TypeName]
		switch {
		case !dataSources[md.TypeName] && !exempt:
			missing = append(missing, md.TypeName)
		case dataSources[md.TypeName] && exempt:
			t.Errorf("%s now has a data source: remove it from resourcesWithoutDataSource", md.TypeName)
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("%s has no data.%s. Every new resource ships with its data source in the same change "+
			"(unit tests, a live acceptance check, docs, an example, and coverage.yaml `by:` on its Get/List operations)", m, m)
	}
	for ty := range resourcesWithoutDataSource {
		if !resources[ty] {
			t.Errorf("resourcesWithoutDataSource names %s, which the provider no longer registers", ty)
		}
	}
}
