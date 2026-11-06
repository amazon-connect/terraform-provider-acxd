// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"os"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// Acceptance tests for the six data sources.
//
// These were written from the Smithy shapes and registered, but until this file nothing had
// ever CALLED them against the service — "modeled, not exercised against the live service". Data sources are
// read-only, so verifying them costs nothing and risks nothing: they read the resources the
// live example-insurance agent already has, and create/modify/delete nothing.
//
// They read a resource built by a different path (SDK scripts, the console, another apply) rather
// than a fixture the test wrote itself. That is the point: a fixture we just created would only prove
// the data source can read our own write, whereas reading something else proves the read MAPPING.
//
// THE IDS ARE DISCOVERED, NOT PINNED, AND THAT WAS A BUG FIX. They used to be constants naming one
// one workspace's agent — `exampleMainMenu`, `db4221ff-…`, `exampleInsuranceKB`. Correct there and
// nowhere else: run the suite against any other workspace and all six of these fail with
// "not found", which reads as six provider regressions and is nothing of the kind. That is exactly
// what happened the first time the suite ran against a different workspace.
//
// Discovery keeps the property the pinning was for while making the suite portable. An explicit
// override is still honoured per test, for anyone who wants to aim one at a specific record.
//
// Run with: TF_ACC=1 ACXD_SDK_API_TOKEN=… ACXD_WORKSPACE_ID=… go test ./internal/provider/ -run TestAccDataSource

// accFixture resolves an identifier from the workspace under test: the first record in a collection,
// or ACXD_ACC_<ENV> if set.
//
// SKIPS, rather than fails, when the collection is legitimately empty — a workspace with no flows
// cannot exercise the flow data source, and calling that a provider defect would be false. But a
// LIST that ERRORS fails the test, because that is a real read failure and skipping it would hide
// precisely what these tests exist to catch.
func accFixture(t *testing.T, env, collection string, keys ...string) string {
	t.Helper()
	if v := os.Getenv("ACXD_ACC_" + env); v != "" {
		return v
	}
	c, err := accClient()
	if err != nil {
		t.Fatalf("could not build a client to discover a %s fixture: %v", collection, err)
	}
	items, err := dsListAll(context.Background(), c, collection)
	if err != nil {
		t.Fatalf("listing %s to discover a fixture failed, which is itself a read defect: %v",
			collection, err)
	}
	if len(items) == 0 {
		t.Skipf("no records in %s in this workspace, so there is nothing for the data source to "+
			"read; set ACXD_ACC_%s to pin one", collection, env)
	}
	v := firstString(items[0], keys...)
	if v == "" {
		t.Fatalf("the first record in %s carries none of %v, so the LIST shape has changed: %v",
			collection, keys, items[0])
	}
	return v
}

// accFixtureApp resolves an application's id AND name from THE SAME record.
//
// Two separate accFixture calls would each take "the first record", and nothing guarantees those are
// the same one — a concurrent create between the two calls would hand the by-name test an id from a
// different application and fail for a reason that has nothing to do with the data source. One record,
// both fields.
func accFixtureApp(t *testing.T) (id, name string) {
	t.Helper()
	if i, n := os.Getenv("ACXD_ACC_APP_ID"), os.Getenv("ACXD_ACC_APP_NAME"); i != "" && n != "" {
		return i, n
	}
	c, err := accClient()
	if err != nil {
		t.Fatalf("could not build a client to discover an application fixture: %v", err)
	}
	items, err := dsListAll(context.Background(), c, "/sdk/applications")
	if err != nil {
		t.Fatalf("listing /sdk/applications to discover a fixture failed, which is itself a read defect: %v", err)
	}
	if len(items) == 0 {
		t.Skip("no applications in this workspace; set ACXD_ACC_APP_ID and ACXD_ACC_APP_NAME to pin one")
	}
	id = firstString(items[0], "applicationId", "id")
	name = firstString(items[0], "name")
	if id == "" || name == "" {
		t.Fatalf("the first application carries no id/name pair, so the LIST shape has changed: %v", items[0])
	}
	return id, name
}

func TestAccDataSourceFlow(t *testing.T) {
	skipUnlessAcc(t)
	accLiveFlowID := accFixture(t, "FLOW_ID", "/sdk/flows", "flowId", "id")
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: `data "acxd_flow" "t" { flow_id = "` + accLiveFlowID + `" }`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.acxd_flow.t", "flow_id", accLiveFlowID),
				// nodes_json must actually come back populated — an empty read would
				// silently look like success.
				// Was: assert the nodes contain "generativeCondition". True of the service's MainMenu and
				// of nothing else, so it broke the moment the fixture stopped being that flow. What
				// matters here is that the read is POPULATED — an empty nodes_json is the failure a
				// read test must catch, and it looks like success otherwise.
				resource.TestCheckResourceAttrWith("data.acxd_flow.t", "nodes_json", func(v string) error {
					return mustContain(v, `"nodeId"`,
						"a flow read must return its node tree; an empty nodes_json reads as success")
				}),
			),
		}},
	})
}

func TestAccDataSourceApplication_byID(t *testing.T) {
	skipUnlessAcc(t)
	accLiveAppID, accLiveAppName := accFixtureApp(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: `data "acxd_application" "t" { id = "` + accLiveAppID + `" }`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.acxd_application.t", "name", accLiveAppName),
				resource.TestCheckResourceAttrSet("data.acxd_application.t", "settings_json"),
			),
		}},
	})
}

// TestAccDataSourceApplication_byName is the more valuable of the two lookups: GET-by-id has
// been unreliable (it returned 400 for every application), so the
// name path — which goes through ListApplications — is the one users will depend on.
func TestAccDataSourceApplication_byName(t *testing.T) {
	skipUnlessAcc(t)
	accLiveAppID, accLiveAppName := accFixtureApp(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: `data "acxd_application" "t" { name = "` + accLiveAppName + `" }`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.acxd_application.t", "id", accLiveAppID),
				resource.TestCheckResourceAttr("data.acxd_application.t", "name", accLiveAppName),
			),
		}},
	})
}

// TestAccDataSourceApplications CREATES ITS OWN APPLICATION rather than reading whatever the
// workspace happens to contain.
//
// It used to assert `applications.# >= 1` with the reason "the workspace contains at least
// example-insurance" — an assumption about one particular workspace, which is exactly the kind of
// thing that works for whoever wrote it and fails for everyone else. Run against a FRESH workspace
// it failed, while its five sibling data-source tests skipped with a usable message. A new team
// member's first workspace is empty, so their first acceptance run hit a red test that said nothing
// about the provider.
//
// Creating the fixture is better than skipping: a skip would leave `acxd_applications` untested in
// precisely the case a newcomer runs, whereas this now exercises the list path anywhere. The
// `depends_on` is required — without it the data source may read before the application exists.
func TestAccDataSourceApplications(t *testing.T) {
	skipUnlessAcc(t)
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: `resource "acxd_application" "ds_fixture" {
 name = "zzprobeAccDSApps"
 description = "acceptance probe for the applications data source"

 settings = {
 language_codes = ["en-US"]
 }
}

data "acxd_applications" "t" {
 depends_on = [acxd_application.ds_fixture]
}`,
			Check: resource.ComposeAggregateTestCheckFunc(
				// A lower bound, not an exact count: the workspace may be shared, so other
				// testers' applications come and go. The fixture above guarantees the 1.
				resource.TestCheckResourceAttrWith("data.acxd_applications.t", "applications.#", func(v string) error {
					return mustBeAtLeast(v, 1, "this test creates its own application, so the list cannot be empty")
				}),
			),
		}},
	})
}

func TestAccDataSourceKnowledgeBase_byName(t *testing.T) {
	skipUnlessAcc(t)
	accLiveKBName := accFixture(t, "KB_NAME", "/sdk/knowledge-bases", "name")
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			// name -> uuid resolution is the whole point of this data source: flows and
			// default_flows reference a KB by its server-assigned uuid, which a user
			// cannot know in advance.
			Config: `data "acxd_knowledge_base" "t" { name = "` + accLiveKBName + `" }`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.acxd_knowledge_base.t", "name", accLiveKBName),
				resource.TestCheckResourceAttrWith("data.acxd_knowledge_base.t", "id", func(v string) error {
					return mustLookLikeUUID(v, "a KB id must be the server uuid, not the name")
				}),
			),
		}},
	})
}

func TestAccDataSourceDataRequest(t *testing.T) {
	skipUnlessAcc(t)
	accLiveDataRequestID := accFixture(t, "DATA_REQUEST_ID", "/sdk/data-requests", "dataRequestId", "id")
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: `data "acxd_data_request" "t" { data_request_id = "` + accLiveDataRequestID + `" }`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.acxd_data_request.t", "data_request_id", accLiveDataRequestID),
				// Was: assert the schema contains "amountDue", true only of the service's exampleGetBilling.
				// Same mistake as the flow test's "generativeCondition" check — a content assertion
				// pinned to one fixture, which fails the moment the fixture is discovered rather than
				// named, and fails for a reason that has nothing to do with the data source.
				//
				// What is worth asserting is that the schema came back as a POPULATED object: an
				// empty or absent response_schema is the read failure this test exists to catch, and
				// it would otherwise look like success.
				resource.TestCheckResourceAttrWith("data.acxd_data_request.t", "response_schema", func(v string) error {
					return mustContain(v, `"properties"`,
						"a data-request read must return its response schema; an empty one reads as success")
				}),
			),
		}},
	})
}

func TestAccDataSourceSlotType(t *testing.T) {
	skipUnlessAcc(t)
	accLiveSlotTypeID := accFixture(t, "SLOT_TYPE_ID", "/sdk/slot-types", "slotTypeId", "id")
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: `data "acxd_slot_type" "t" { slot_type_id = "` + accLiveSlotTypeID + `" }`,
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttr("data.acxd_slot_type.t", "slot_type_id", accLiveSlotTypeID),
				resource.TestCheckResourceAttrWith("data.acxd_slot_type.t", "values.#", func(v string) error {
					return mustBeAtLeast(v, 1, "exampleClaimType has enumerated values")
				}),
			),
		}},
	})
}
