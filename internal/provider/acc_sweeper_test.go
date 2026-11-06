// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// Test sweepers: the cleanup path for orphans a CheckDestroy never gets to run for.
//
// A test that panics, a `go test -timeout` kill, or a ^C between apply and destroy all leave
// live records behind, and this is not theoretical — one interrupted run left 203 orphaned
// records in the shared workspace. Sweep them with:
//
//	ACXD_SDK_API_TOKEN=… ACXD_WORKSPACE_ID=… go test ./internal/provider/ -sweep=the service
//
// and one collection at a time with -sweep-run=acxd_flow. The sweep flag bypasses the tests
// entirely (resource.TestMain), so TF_ACC is not needed and nothing is created.
//
// THE WORKSPACE IS SHARED with other testers whose applications, flows and knowledge bases
// must never be touched. The only thing standing between a sweep and their work is
// accSweepNameRe: a record is deleted if, and only if, its own name begins with "zzprobe",
// which is the prefix every fixture in this suite uses. An entry whose name cannot be read at
// all is skipped rather than guessed at.

// TestMain gives `go test` the -sweep flags. Without it the flags parse and are then
// silently ignored, which looks exactly like a sweep that found nothing.
func TestMain(m *testing.M) {
	resource.TestMain(m)
}

// accSweepNameRe matches the fixture prefix, case-insensitively because the service
// lower-cases some identifiers on the way out.
var accSweepNameRe = regexp.MustCompile(`(?i)^zzprobe`)

// Bounds for a sweep delete. Only the asynchronous collections spend them.
const (
	accSweepDeleteWait = 30 * time.Second
	accSweepDeletePoll = 3 * time.Second
)

// The sweepers are derived from accProbes (acc_destroy_test.go), so a collection is described
// once and both the per-test destroy check and the orphan cleanup follow from it. Only
// top-level collections get one: a sub-collection has no independent existence, and its
// parent may well belong to someone else.
func init() {
	for typeName, p := range accProbes {
		if p.nameKeys == nil {
			continue
		}
		resource.AddTestSweepers(typeName, &resource.Sweeper{
			Name: typeName,
			F:    func(region string) error { return accSweepCollection(region, p) },
		})
	}
}

// accSweepCollection deletes every zzprobe-prefixed record in one collection.
//
// region IS an AWS region: the GA gateway is api.acxd.connect.<region>.amazonaws.com, so
// `-sweep=the service` is the spelling that means something here.
func accSweepCollection(region string, p accProbe) error {
	// The sweeper DELETES. It never goes through testAccPreCheck, so it needs its own refusal:
	// `-sweep=` plus a shell that happens to hold production credentials would otherwise delete
	// every zzprobe-named record in production. Same allowlist, same reasoning as the guard used
	// by the acceptance tests.
	if ok, why := accCurrentTarget().safeToMutate(); !ok && os.Getenv(accProdOptIn) != "1" {
		return fmt.Errorf("refusing to sweep (DELETE) this target: %s. Set %s=1 only if you truly "+
			"mean to delete zzprobe-named records there", why, accProdOptIn)
	}
	c, err := accClientForRegion(region)
	if err != nil {
		return err
	}
	ctx := context.Background()
	items, err := dsListAll(ctx, c, p.list)
	if err != nil {
		return fmt.Errorf("list %s: %w", p.list, err)
	}
	var errs []error
	for _, it := range items {
		name := firstString(it, p.nameKeys...)
		if name == "" || !accSweepNameRe.MatchString(name) {
			continue
		}
		id := firstString(it, p.idKeys...)
		if id == "" {
			// Matched the prefix but has no addressable id: DELETE would build a path with an
			// empty last segment, which is an unmatched route (403), not a deletion.
			log.Printf("[WARN] sweeper: %s %q has no id in its listing; skipping", p.list, name)
			continue
		}
		log.Printf("[INFO] sweeper: deleting %s %q (%s)", p.list, name, id)
		if err := accSweepDelete(ctx, c, p, id); err != nil {
			errs = append(errs, fmt.Errorf("delete %s/%s: %w", p.list, id, err))
		}
	}
	return errors.Join(errs...)
}

// accSweepDelete removes one record, retrying only for the collections whose deletion is
// asynchronous. A knowledge base answers 400 "…creation or deletion is still in-progress"
// while an earlier operation finishes, and an interrupted run is precisely how a workspace
// ends up full of knowledge bases in that state.
func accSweepDelete(ctx context.Context, c *client.Client, p accProbe, id string) error {
	path := p.list + "/" + id
	deadline := time.Now().Add(accSweepDeleteWait)
	for {
		res, err := c.Do(ctx, "DELETE", path, nil)
		if err == nil || (res != nil && res.Status == 404) {
			return nil // 404 ⇒ already gone, which is the outcome we wanted
		}
		if !p.async || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(accSweepDeletePoll)
	}
}
