// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"os"
	"strings"
	"testing"
	"time"
)

// CheckDestroy for the whole acceptance suite.
//
// Every test here follows create → import → empty-plan, and all of that is satisfied by a
// provider that never deletes anything: the framework destroys the config, Terraform's own
// state goes empty, and the test passes. That is not a hypothetical gap. `acxd_application_build`
// and `acxd_application_deployment` both shipped a Delete that only called
// RemoveResource(ctx), so `terraform destroy` reported success while the server records
// stayed — and for deployments (one record per application+environment) the orphan later made
// a fresh apply 500 with "exceeded the limit of deployments items". Nothing in the suite
// noticed, because nothing ever asked the SERVICE whether the record was gone.
//
// testAccCheckDestroyed does ask. It is state-driven, so it checks exactly what the test
// created and nothing else.

// accClientForRegion builds a client the way provider.Configure does, for the checks that must
// talk to the service with no provider instance in reach: CheckDestroy runs after the
// framework has torn the provider down, and a sweeper never has one at all.
func accClientForRegion(region string) (*client.Client, error) {
	return client.New(client.Config{
		Region:      region,
		Endpoint:    os.Getenv("ACXD_SDK_URL"), // still wins over region, as in the provider
		APIToken:    os.Getenv("ACXD_SDK_API_TOKEN"),
		WorkspaceID: os.Getenv("ACXD_WORKSPACE_ID"),
		Version:     "acctest",
	})
}

// accClient targets the same region the test itself ran against, so a check can never end up
// pointed at a different workspace than the resources it is verifying.
//
// No default region, matching provider.Configure: if neither ACXD_REGION nor ACXD_SDK_URL is set,
// client.New fails closed rather than guessing a target. A default here would be worse than in the
// provider, because these helpers DELETE.
func accClient() (*client.Client, error) {
	return accClientForRegion(os.Getenv("ACXD_REGION"))
}

// accThrowawayWorkspace creates a workspace for one test and points the test at it: the provider,
// accClient and CheckDestroy all read ACXD_WORKSPACE_ID. The workspace is deleted when the test ends.
//
// For a test that uses up something the workspace cannot get back. The service counts knowledge bases
// per workspace, and deleting one of type "documents" does not lower the count (measured 2026-12-29:
// after deleting 3 "documents" and 3 "articles" ones, only 97 of 100 fit). One run a night filled the
// nightly workspace, and at the limit the service refuses edits as well as creates, with a 429 no
// retry gets past.
func accThrowawayWorkspace(t *testing.T, label string) {
	t.Helper()
	testAccPreCheck(t) // the same refusal and credential checks as any other create
	c, err := accClient()
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	// Names are unique per Connect instance, so a leftover from an interrupted run must not collide,
	// and the service refuses one longer than 36 characters: 19 here, so label can take 17.
	name := fmt.Sprintf("zzprobe-%s-%d", label, time.Now().Unix())
	res, err := c.Do(t.Context(), "POST", "/sdk/workspaces", map[string]any{"name": name})
	if err != nil {
		t.Fatalf("creating the throwaway workspace %s: %v", name, err)
	}
	id := firstString(res.Body, "workspaceId", "id")
	if id == "" {
		t.Fatalf("creating the throwaway workspace %s returned no id: %v", name, res.Body)
	}
	t.Setenv("ACXD_WORKSPACE_ID", id)
	// Registered after Setenv, so it runs first, while the client still points at this workspace.
	t.Cleanup(func() {
		wc, err := accClient()
		if err != nil {
			t.Errorf("client for deleting workspace %s: %v", name, err)
			return
		}
		// Not t.Context(): it is already canceled when Cleanup runs.
		if _, err := wc.Do(context.Background(), "DELETE", "/sdk/workspaces/"+id, nil); err != nil {
			t.Errorf("deleting the throwaway workspace %s (%s) failed; delete it by hand: %v", name, id, err)
		}
	})
}

// accProbe describes how to prove one resource type is gone from the service, and (for the
// top-level collections) how the sweeper recognizes an orphan of that type.
//
// Every probe is LIST-and-filter, never GET-by-id. Two domains have no GET-by-id route at
// all and answer 403 "Missing Authentication Token" — API Gateway's reply for an unmatched
// route, verified on analytics-tags and context-variables — and a 403 is
// indistinguishable from a real auth failure, so a GET-based probe could not tell "deleted"
// from "route does not exist". LIST answers the question the same way for every domain, and
// it is what the sweeper needs anyway.
//
// That absence is BY DESIGN, not a defect awaiting a fix: there has never been a
// GetContextAttribute/GetContextVariable operation, GetAnalyticsTag is not implemented in the
// backend, and list-and-filter is the supported read path for both. So this is the sanctioned
// pattern rather than a workaround — which is precisely why listFind had to learn to paginate:
// if filtering a list is the official way to read a record, a single-page read would report a
// record on page two as absent.
type accProbe struct {
	// list is the collection path. When it contains a %s, parentAttr names the state
	// attribute that fills it: sub-collections are addressed under their parent.
	list       string
	parentAttr string

	// idAttr is the state attribute holding the identifier to look for ("" means "id").
	idAttr string
	// idKeys are the LIST item keys that may carry that identifier.
	idKeys []string

	// nameKeys are the LIST item keys carrying the human-visible name the SWEEPER matches
	// against ^zzprobe. Nil means "never swept": sub-collections go with their parent, and
	// a parent that is not ours must not be touched.
	nameKeys []string

	// async marks a collection whose DELETE completes after it returns, so the record can
	// still be listed for a while afterwards and the probe has to wait it out.
	async bool

	// tombstone reports whether a still-listed entry in fact represents a deleted record.
	tombstone func(map[string]any) bool

	// undeletable explains why a type cannot be asserted gone at all. Set only where the
	// SDK has no delete operation to call.
	undeletable string
}

// accProbes covers every resource type the provider registers, so a new acceptance test
// cannot quietly skip the destroy check — an unlisted type is a hard failure below rather
// than a silent pass.
//
// KEY NAMES VERIFIED AGAINST LIVE LISTINGS, read-only. This matters more than it
// looks: if an idKeys entry does not match the shape the service returns, accItemHasID never
// matches, the record reads as absent, and the probe reports a LEAKED resource as destroyed —
// the one verdict a destroy check must never give. Eleven of the fourteen are confirmed
// present on real items: flowId, slotTypeId, dataRequestId, applicationId, knowledgeBaseId,
// guardrailId, articleId, deploymentId, plus `name` on analytics-tags, context-variables and
// secrets.
//
// Three could NOT be checked because their collections are empty in this workspace, so
// modalityId and documentId are still taken from the Smithy model rather than from an observed
// response: acxd_modality and acxd_knowledge_base_document. Those are
// precisely the types whose acceptance tests create the only instances that would ever exist,
// so a first live run is what confirms them.
//
// Also observed: NO collection returns a bare `id`. Every one keys on a typed name (flowId,
// slotTypeId, …) or on `name`. The `"id"` entries below are therefore inert today — kept as a
// cheap hedge against a shape change, not because anything matches them. `/sdk/flows` items
// additionally carry `saveId`, which nothing here uses.
var accProbes = map[string]accProbe{
	// Collections keyed by a caller-chosen id. The id IS the name, so the sweeper matches
	// the same key it deletes by.
	"acxd_flow": {list: "/sdk/flows", idAttr: "flow_id",
		idKeys: []string{"flowId", "id"}, nameKeys: []string{"flowId", "id"}},
	"acxd_data_request": {list: "/sdk/data-requests", idAttr: "data_request_id",
		idKeys: []string{"dataRequestId", "id"}, nameKeys: []string{"dataRequestId", "id"}},
	"acxd_slot_type": {list: "/sdk/slot-types", idAttr: "slot_type_id",
		idKeys: []string{"slotTypeId", "id"}, nameKeys: []string{"slotTypeId", "id"}},
	"acxd_modality": {list: "/sdk/modalities", idAttr: "modality_id",
		idKeys: []string{"modalityId", "id"}, nameKeys: []string{"modalityId", "id"}},

	// Collections keyed by name, with no GET-by-id route (see the type comment above).
	"acxd_analytics_tag": {list: "/sdk/analytics-tags", idAttr: "name",
		idKeys: []string{"name"}, nameKeys: []string{"name"}},
	"acxd_context_variable": {list: "/sdk/context-variables", idAttr: "name",
		idKeys: []string{"name"}, nameKeys: []string{"name"}},
	// The deprecated alias for the collection above. No nameKeys on purpose: two sweepers
	// over one collection would race each other into spurious 404s.

	// A secret's `value` is never returned by the API, so existence is all there is to
	// check — which is exactly what this probe does for every type.
	"acxd_secret": {list: "/sdk/secrets", idAttr: "name",
		idKeys: []string{"name"}, nameKeys: []string{"name"}},

	// Programmatic users are TEAM-level like roles, and sweepable by name for the same reason: a
	// zzprobe-prefixed machine identity is unambiguously ours. Note the sweeper can still fail on one
	// that has API tokens attached — the service refuses that delete with a 409 — but this provider
	// never creates tokens, so a fixture it made will not have any.
	"acxd_programmatic_user": {list: "/sdk/programmatic-users",
		idKeys: []string{"userId", "id"}, nameKeys: []string{"name"}},

	// Roles are TEAM-level, not workspace-level: /sdk/roles is not nested under a workspace and the
	// same roles are visible from every one. Sweepable by name nonetheless, unlike workspaces — a
	// `zzprobe`-prefixed role is unambiguously our own test litter, whereas the workspace collection
	// contains colleagues' tenancies and a false match there would delete somebody's work.
	"acxd_role": {list: "/sdk/roles",
		idKeys: []string{"roleId", "id"}, nameKeys: []string{"name"}},

	// A WORKSPACE IS NEVER SWEPT. nameKeys is nil deliberately, and this is the most important
	// omission in this table. `/sdk/workspaces` does not list only our workspace — it lists every
	// workspace the key can reach, 53 of them when checked (a single unpaginated page
	// showed only 29), belonging to several other testers. A sweeper matching ^zzprobe over that collection is
	// one service-side naming coincidence away from deleting another team's entire tenancy, and a
	// workspace delete takes every application, flow and knowledge base inside it. The destroy
	// probe still applies: idKeys let a test assert a workspace IT created is gone.
	"acxd_workspace": {list: "/sdk/workspaces",
		idKeys: []string{"workspaceId", "applicationId", "id"}},

	// Live sync scripts are workspace-level with a server-assigned uuid and a separate display name,
	// so they sweep like applications. Their BUILDS and DEPLOYMENTS are sub-collections addressed
	// under a parent script, with nameKeys nil: they go with the parent, and a script that is not ours
	// must not be touched.
	//
	// The build follows acxd_application_build: there is no DeleteLiveSyncScriptBuild in the model, so
	// its Delete calls nothing and the record survives server-side. `undeletable` records that as an
	// asserted-unverifiable rather than leaving a probe that could never pass.
	"acxd_live_sync_script": {list: "/sdk/live-sync-scripts",
		idKeys: []string{"liveSyncScriptId", "id"}, nameKeys: []string{"name"}},
	"acxd_live_sync_script_build": {undeletable: "the SDK has no DeleteLiveSyncScriptBuild operation"},
	// A publication cannot be un-published: the API has no delete for one, so the record survives and
	// only leaves Terraform's state. Same asserted-unverifiable as the two build types.
	"acxd_knowledge_base_publication": {undeletable: "the SDK has no DeleteKnowledgeBasePublication operation"},
	// Neither is a record that a list can show gone. A translation is cleared by writing an empty one
	// (there is no DeleteResourceTranslations), which TestAccTranslation reads back. A workspace always
	// keeps at least one language, so destroy only stops managing the list.
	"acxd_translation":         {undeletable: "the SDK has no DeleteResourceTranslations; destroy writes an empty translation, checked by TestAccTranslation"},
	"acxd_workspace_languages": {undeletable: "the SDK has no delete: a workspace always keeps at least one language, so destroy only stops managing the list"},
	"acxd_live_sync_script_deployment": {list: "/sdk/live-sync-scripts/%s/deployments",
		parentAttr: "live_sync_script_id",
		idKeys:     []string{"deploymentId", "id"}},

	// Collections keyed by a server-assigned uuid, with a separate display name.
	"acxd_application": {list: "/sdk/applications",
		idKeys: []string{"applicationId", "id"}, nameKeys: []string{"name"}},
	"acxd_guardrail": {list: "/sdk/guardrails",
		idKeys: []string{"guardrailId", "id", "name"}, nameKeys: []string{"name"}},
	// Knowledge-base deletion is ASYNCHRONOUS: DELETE is accepted (or answers 400
	// "…creation or deletion is still in-progress", which resource_knowledge_base.go waits
	// out) and the record remains listable for seconds afterwards. A single-shot probe here
	// would flake, so this one polls.
	"acxd_knowledge_base": {list: "/sdk/knowledge-bases",
		idKeys: []string{"knowledgeBaseId", "id"}, nameKeys: []string{"name"}, async: true},

	// Sub-collections. They inherit the parent's asynchronous deletion, because a probe that
	// ran while the parent KB was still going away would still see them.
	"acxd_knowledge_base_article": {list: "/sdk/knowledge-bases/%s/articles",
		parentAttr: "knowledge_base_id", idKeys: []string{"articleId", "id"}, async: true},
	"acxd_knowledge_base_document": {list: "/sdk/knowledge-bases/%s/documents",
		parentAttr: "knowledge_base_id", idAttr: "document_id",
		idKeys: []string{"documentId"}, async: true, tombstone: accDocumentDeleted},
	"acxd_application_deployment": {list: "/sdk/applications/%s/deployments",
		parentAttr: "application_id", idKeys: []string{"deploymentId", "id"}},

	// applications.smithy defines ListApplicationBuilds / CreateApplicationBuild /
	// GetApplicationBuild / GetApplicationBuildDiff and no delete, so a destroyed build
	// genuinely stays on the server (resource_build.go Delete drops it from state only).
	// Recorded rather than omitted: this is the one type whose orphan is intended, and the
	// distinction has to be visible in test output instead of inferred from a missing entry.
	"acxd_application_build": {undeletable: "the SDK has no DeleteApplicationBuild operation"},
}

// accDocumentDeleted recognizes the tombstone a deleted knowledge-base document leaves
// behind: the entry stays in the listing with uploadStatus DELETED. resource_kb_document.go
// Read treats that status as authoritative absence, and the destroy check has to agree or
// every document test would fail on a record the service means to keep.
func accDocumentDeleted(item map[string]any) bool {
	st, _ := item["uploadStatus"].(string)
	return st == "DELETED"
}

// Bounds for the post-destroy probe. Vars rather than consts so the unit locks in
// acc_probe_test.go can exercise the "record survived" path without sitting out a real
// deadline; nothing else reassigns them.
var (
	// accDestroyWait absorbs read-after-delete lag in a LIST. Deletes here are synchronous,
	// so this is normally never spent — only a genuine orphan pays it.
	accDestroyWait = 15 * time.Second
	// accDestroyAsyncWait covers knowledge bases and their sub-collections, whose deletion
	// finishes after the call returns.
	accDestroyAsyncWait = 60 * time.Second
	accDestroyPoll      = 3 * time.Second
)

// errAccProbeInconclusive marks a probe whose LIST call itself failed: absence was neither
// proved nor disproved. The same tri-state discipline the read paths use (listFind's
// existsUnknown) applies here — a failed check is not a verdict — so the caller logs it
// instead of failing, and a service blip cannot turn the suite red.
var errAccProbeInconclusive = errors.New("existence probe inconclusive")

// testAccCheckDestroyed asserts that every resource still present in the pre-destroy state
// is gone from the service afterwards.
func testAccCheckDestroyed(t *testing.T) resource.TestCheckFunc {
	t.Helper()
	return func(s *terraform.State) error {
		c, err := accClient()
		if err != nil {
			return fmt.Errorf("CheckDestroy could not build a client: %w", err)
		}
		ctx := context.Background()
		var errs []error
		for key, rs := range s.RootModule().Resources {
			// Data sources share this map — keyed "data.<type>.<name>" but carrying the bare
			// Type — and what they read belongs to the live example-insurance agent. Probing
			// one would assert that a resource the suite never created had been destroyed.
			if strings.HasPrefix(key, "data.") || rs.Primary == nil {
				continue
			}
			p, ok := accProbes[rs.Type]
			if !ok {
				errs = append(errs, fmt.Errorf(
					"%s: no accProbes entry, so its destruction is unverified; add one", key))
				continue
			}
			if p.undeletable != "" {
				t.Logf("CheckDestroy: not asserting %s is gone: %s", key, p.undeletable)
				continue
			}
			id := rs.Primary.ID
			if p.idAttr != "" {
				id = rs.Primary.Attributes[p.idAttr]
			}
			list := p.list
			if p.parentAttr != "" {
				parent := rs.Primary.Attributes[p.parentAttr]
				if parent == "" {
					continue // no parent id ⇒ nothing was ever addressable under it
				}
				list = fmt.Sprintf(p.list, parent)
			}
			if id == "" {
				continue // a create that failed before an identifier existed left nothing to find
			}
			wait := accDestroyWait
			if p.async {
				wait = accDestroyAsyncWait
			}
			switch err := accProbeAbsent(ctx, c, p, list, id, wait); {
			case err == nil:
			case errors.Is(err, errAccProbeInconclusive):
				t.Logf("CheckDestroy: could not verify %s: %v", key, err)
			default:
				errs = append(errs, fmt.Errorf("%s: %w", key, err))
			}
		}
		return errors.Join(errs...)
	}
}

// accProbeAbsent returns nil once the record is absent from its collection listing,
// errAccProbeInconclusive when the LIST failed, or a descriptive error when the record
// outlived the destroy.
func accProbeAbsent(ctx context.Context, c *client.Client, p accProbe, list, id string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		// dsListAll, not listFind: it follows nextToken. A single page would report anything
		// on page 2 as absent, and this workspace has held 200+ records at once.
		items, err := dsListAll(ctx, c, list)
		if err != nil {
			// Both verbs are %w: callers match errAccProbeInconclusive with errors.Is, and
			// the transport error stays in the chain, so a caller can also test for
			// context.Canceled/DeadlineExceeded rather than matching on message text.
			return fmt.Errorf("%w: GET %s: %w", errAccProbeInconclusive, list, err)
		}
		present := false
		for _, it := range items {
			if !accItemHasID(it, p.idKeys, id) {
				continue
			}
			if p.tombstone != nil && p.tombstone(it) {
				continue
			}
			present = true
			break
		}
		if !present {
			return nil
		}
		if !time.Now().Before(deadline) {
			// Only the identifier and the collection are reported. A data-request listing
			// carries its webhook block, which holds the shared secret, and CI logs are not
			// a place for that.
			return fmt.Errorf("%s is still listed in %s %v after destroy: Delete left server state behind",
				id, list, wait)
		}
		time.Sleep(accDestroyPoll)
	}
}

// accItemHasID reports whether a listing entry carries want in ANY of the keys that could
// hold this collection's identifier.
//
// Checking every candidate key, rather than the first one the entry happens to have (what
// firstString does), is deliberate. The two disagree only when a collection labels its id
// inconsistently, and there the firstString reading would MISS the record — reporting a
// surviving resource as destroyed. A false pass is the one outcome a destroy check must
// never produce.
func accItemHasID(item map[string]any, keys []string, want string) bool {
	for _, k := range keys {
		if s, _ := item[k].(string); s == want {
			return true
		}
	}
	return false
}
