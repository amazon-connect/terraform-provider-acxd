// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// Shared refresh/hydration helpers and the tri-state existence type, used by every
// resource's Read.
//
// This file used to hold `simpleResource`, a generic fields_json passthrough that backed
// guardrail / modality / context_attribute / analytics_tag / secret. All five now have
// typed schemas of their own, so the generic base is gone
// and only the genuinely shared helpers remain.

import (
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// mergeJSON parses a JSON object string into a map (empty string → empty map).
func mergeJSON(s string) (map[string]any, error) {
	if s == "" {
		return map[string]any{}, nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, fmt.Errorf("fields_json is not a valid JSON object: %w", err)
	}
	return m, nil
}

// refreshDeclaredJSON refreshes a JSON-object attribute from the server's version of
// that object, PROJECTED onto the shape the config declares, so a console edit to
// something the config manages becomes a visible diff.
//
// The projection is the whole trick. These objects (application.settings, a KB's llm
// config, the generic fields_json) come back enriched: server-managed extras
// (createdAt/updatedBy) plus every field the server defaulted on the caller's behalf.
// Adopting the response wholesale would put keys in state that the config can never
// produce, so the first plan after a refresh would show a diff that no apply can ever
// settle. Detecting drift in what the user manages is the goal; mirroring the server's
// full object is not.
//
// When nothing changed the ORIGINAL bytes are returned, so key ordering never churns
// even though the SDK re-serializes in its own order.
func refreshDeclaredJSON(prior types.String, obj any, skipKeys ...string) types.String {
	body, ok := obj.(map[string]any)
	if !ok || len(body) == 0 {
		return prior
	}
	declared, err := mergeJSON(prior.ValueString())
	if err != nil || len(declared) == 0 {
		return prior // unparseable or nothing declared → nothing to compare against
	}
	// Skipped keys keep their declared value: pass them through the projection untouched.
	filtered := make(map[string]any, len(body))
	for k, v := range body {
		filtered[k] = v
	}
	for _, k := range skipKeys {
		delete(filtered, k)
	}
	projected := projectJSON(declared, filtered)
	if reflect.DeepEqual(declared, projected) {
		return prior
	}
	b, err := json.Marshal(projected)
	if err != nil {
		return prior
	}
	return types.StringValue(string(b))
}

// projectJSON returns the server value narrowed to the shape of the declared value.
//
// Recursion matters because the enrichment is NESTED, not just top level: the live
// application declares `thresholds: {incomprehensionCount: 2}` and the server returns
// that object with its remaining defaults filled in. A top-level-only projection would
// adopt the whole enriched subtree and diff forever.
//
// Rules:
// - object vs object: keep only the declared keys, recursing into each. A declared key
// the server omits keeps its declared value — absent ≠ removed (same discipline as
// the `existence` tri-state).
// - array vs array: project element-wise. A server array that is longer carries a
// genuinely NEW element, so it is taken verbatim (extras included) — that is real
// drift the user has to reconcile in config, and hiding it would be worse.
// - anything else: the server value wins. That includes a type change, which is drift.
func projectJSON(declared, server any) any {
	switch d := declared.(type) {
	case map[string]any:
		s, ok := server.(map[string]any)
		if !ok {
			return server
		}
		out := make(map[string]any, len(d))
		for k, dv := range d {
			if sv, present := s[k]; present {
				out[k] = projectJSON(dv, sv)
			} else {
				out[k] = dv
			}
		}
		return out
	case []any:
		s, ok := server.([]any)
		if !ok {
			return server
		}
		out := make([]any, 0, len(s))
		for i, sv := range s {
			if i < len(d) {
				out = append(out, projectJSON(d[i], sv))
			} else {
				out = append(out, sv)
			}
		}
		return out
	default:
		return server
	}
}

// refreshOptionalString hydrates an Optional string attribute from a response value.
//
// The subtlety is the null/"" boundary. Our write paths omit an empty string from the
// request body, so the server reports an unset field as "" (or omits it) — writing that
// "" over a NULL state value would show `"" -> null` on every plan, forever. So:
// - value absent from the response → no information, keep state
// - server "" with a null state value → both mean "unset", keep state
// - anything else → adopt the server value, including a server-side clear of a
// previously non-empty value (that is real drift and should be visible)
func refreshOptionalString(prior types.String, v any) types.String {
	s, ok := v.(string)
	if !ok {
		return prior
	}
	if s == "" && prior.IsNull() {
		return prior
	}
	return types.StringValue(s)
}

// existence is a tri-state so callers can distinguish "absent" from "couldn't tell".
type existence int

const (
	existsUnknown existence = iota // the check itself failed — do NOT infer deletion
	existsYes
	existsNo
)
