// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/amazon-connect/terraform-provider-acxd/internal/client"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// dsLookup is the shared by-id-or-by-name resolution every singular data source needs.
//
// EXTRACTED RATHER THAN COPIED, and the reason is a bug this provider already had. The
// resolve-then-hydrate dance is ~80 lines of exactly-one-of validation, GET-or-LIST, ambiguity
// handling and not-found diagnostics. Copied into eight files it would be eight chances to diverge —
// and the defect that made `analytics_tag` import return only its name was precisely two read paths
// disagreeing. One implementation cannot disagree with itself.
//
// THREE LOOKUP MODES, because the API is not uniform and pretending otherwise would mean lying in a
// schema:
//
// - BY ID AND NAME — `guardrails`, `roles`, `programmatic-users`, `workspaces`. Server-assigned
// UUID plus a human name, so the name→id resolution is the point of the data source.
// - BY NAME ONLY — `secrets`, `context-variables`, `analytics-tags`. These collections have no id
// field at all; the name IS the key. Nothing to resolve, so the value is asserting existence.
// - BY ID ONLY — `modalities`, whose records carry `modalityId` and no name.
//
// `canGetByID` is separate from having an id: `context-variables` and `analytics-tags` have **no
// GET-by-id route**, so those resolve
// by listing and filtering. Encoding that per collection keeps the difference in one table rather
// than scattered through eight Read methods.
type dsLookup struct {
	label      string   // singular, lower case, for diagnostics: "guardrail"
	typeName   string   // "acxd_guardrail", for diagnostic summaries
	collection string   // "/sdk/guardrails"
	idKeys     []string // response keys carrying the id, in preference order; empty when name-keyed
	nameKey    string   // response key carrying the name; empty when id-only
	canGetByID bool     // false → resolve by listing, because there is no GET-by-id route
}

func (l dsLookup) hasID() bool   { return len(l.idKeys) > 0 }
func (l dsLookup) hasName() bool { return l.nameKey != "" }

// selector renders what a config may set, for diagnostics that name the real options.
func (l dsLookup) selector() string {
	switch {
	case l.hasID() && l.hasName():
		return "exactly one of `id` or `name`"
	case l.hasName():
		return "`name`"
	default:
		return "`id`"
	}
}

// validate enforces the selector at validate time, before any request is made.
//
// Unknown is deliberately NOT treated as absent. A lookup keyed off another resource's computed
// attribute is unknown at plan time, and rejecting it would break the dependency edge the data source
// exists to serve — the bug `acxd_programmatic_user` shipped with once.
func (l dsLookup) validate(id, name types.String, diags *diag.Diagnostics) {
	gotID, _ := configuredString(id)
	gotName, _ := configuredString(name)
	unknown := id.IsUnknown() || name.IsUnknown()

	switch {
	case !l.hasID() && gotID != "":
		diags.AddError("Invalid "+l.typeName+" data source",
			fmt.Sprintf("`%s` records have no id — the collection is keyed by name. Set %s.",
				l.label, l.selector()))
	case !l.hasName() && gotName != "":
		diags.AddError("Invalid "+l.typeName+" data source",
			fmt.Sprintf("`%s` records have no name field. Set %s.", l.label, l.selector()))
	case gotID != "" && gotName != "":
		diags.AddError("Invalid "+l.typeName+" data source",
			fmt.Sprintf("Set %s, not both.", l.selector()))
	case gotID == "" && gotName == "" && !unknown:
		diags.AddError("Invalid "+l.typeName+" data source",
			fmt.Sprintf("Set %s.", l.selector()))
	}
}

// fetch resolves one record, or reports why it could not.
//
// A data source ERRORS rather than returning an empty result: it has no prior state to protect, and
// interpolating nulls into a configuration silently produces a broken application instead of a failed plan.
func (l dsLookup) fetch(ctx context.Context, c *client.Client, id, name string, diags *diag.Diagnostics) map[string]any {
	if id != "" && l.canGetByID {
		res, err := c.Do(ctx, "GET", l.collection+"/"+url.PathEscape(id), nil)
		if err != nil {
			if res != nil && res.Status == 404 {
				diags.AddError(strings.ToUpper(l.label[:1])+l.label[1:]+" not found",
					fmt.Sprintf("No %s with id %q exists in this workspace.", l.label, id))
				return nil
			}
			if isAuthDenial(res, err) {
				authDenialError(diags, l.label+" "+id, err)
				return nil
			}
			diags.AddError("Read "+l.typeName+" data source failed", err.Error())
			return nil
		}
		if res == nil {
			diags.AddError("Read "+l.typeName+" data source failed",
				"the request returned neither a response nor an error")
			return nil
		}
		return res.Body
	}

	// LIST and filter. Used for name lookups, and for id lookups on the collections that have no
	// GET-by-id route at all.
	items, err := dsListAll(ctx, c, l.collection)
	if err != nil {
		want := "name " + name
		if name == "" {
			want = "id " + id
		}
		diags.AddError("Read "+l.typeName+" data source failed",
			fmt.Sprintf("Could not list %ss to resolve %s: %s", l.label, want, err))
		return nil
	}

	field, want := l.nameKey, name
	if name == "" {
		field, want = "", id // match against any of idKeys
	}

	var matches []map[string]any
	for _, it := range items {
		if field != "" {
			if v, _ := it[field].(string); v == want {
				matches = append(matches, it)
			}
			continue
		}
		if firstString(it, l.idKeys...) == want {
			matches = append(matches, it)
		}
	}

	switch len(matches) {
	case 0:
		by := fmt.Sprintf("named %q", want)
		if name == "" {
			by = fmt.Sprintf("with id %q", want)
		}
		diags.AddError(strings.ToUpper(l.label[:1])+l.label[1:]+" not found",
			fmt.Sprintf("No %s %s exists in this workspace. %d were listed.", l.label, by, len(items)))
		return nil
	case 1:
		return matches[0]
	default:
		// NEVER pick one silently. The SDK enforces no uniqueness on names, so an arbitrary choice
		// would bind a config to whichever record happened to sort first — and that can change
		// between runs, moving a reference with no diff to explain it.
		sel := "Select by `id` instead."
		if !l.hasID() {
			sel = "Names are the only key for this collection, so the duplicate must be resolved in the service."
		}
		diags.AddError("Ambiguous "+l.label+" name",
			fmt.Sprintf("%d %ss are named %q. %s", len(matches), l.label, want, sel))
		return nil
	}
}

// resolveID returns the id a fetched record carries, falling back to the requested one.
// Empty means the record exists but is unusable as a reference, which is worth an error at the call
// site rather than silently writing an empty id into state.
func (l dsLookup) resolveID(body map[string]any, requested string) string {
	if got := firstString(body, l.idKeys...); got != "" {
		return got
	}
	return requested
}
