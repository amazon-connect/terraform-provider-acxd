// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The context_variables value mapping has to be an exact round trip, or every plan after an apply
// reports drift that is not there: the config writes a string, the service returns a JSON document,
// and the two are compared as strings.
//
// The case worth a test of its own is a string whose own text is valid JSON. `"\"42\""` in HCL means
// the string "42"; if it read back as the bare 42 the next plan would call that a change forever.
func TestContextVariableValueRoundTrips(t *testing.T) {
	for _, written := range []string{
		"gold-tier",
		"42",
		"true",
		"null",
		`{"a":1}`,
		`[1,2]`,
		`"42"`,
		`"true"`,
		"42abc",
		"42 43",
		"",
		// Added after the CloudFormation side was reviewed and these cases were found missing there.
		// Every one round-trips exactly here, including the three the Jackson implementation
		// normalises (1e10, 1E+10, 1.50) and the exponent it cannot represent at all (1e400).
		"0.1234567890123456789",
		"1e10",
		"1E+10",
		"1.50",
		"1e400",
		"-7",
		`{"a":{"b":[1,{"c":2}]}}`,
	} {
		if got := documentToString(jsonOrString(written)); got != written {
			t.Errorf("round trip changed the value: wrote %q, read back %q", written, got)
		}
	}
}

// json.Number keeps the raw text, so no numeric form is rewritten and no precision is lost. Without
// UseNumber every one of these decodes to a float64 and comes back changed -- and the first is the
// serious one, because the truncation happens on the way TO the service, not just on read-back.
func TestNumericPrecisionAndFormAreExact(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"0.1234567890123456789", "0.1234567890123456789"}, // float64 gives 0.12345678901234568
		{"1e10", "1e10"},   // float64 gives 10000000000
		{"1E+10", "1E+10"}, // float64 gives 10000000000
		{"1.50", "1.50"},   // float64 gives 1.5
		{"1e400", "1e400"}, // float64 overflows to +Inf
	} {
		if got := documentToString(jsonOrString(tc.in)); got != tc.want {
			t.Errorf("%q: expected %q, got %q", tc.in, tc.want, got)
		}
	}
}

// The JSON null literal is a legitimate Document value and must survive. The CloudFormation side had a
// defect here -- it collapsed the literal and an absent field to the same thing, so a config writing
// null had the value vanish from state and report a change on every plan. Go is correct by construction
// (nil marshals back to null), and this pins it so a future refactor cannot regress it quietly.
func TestNullLiteralSurvives(t *testing.T) {
	if got := documentToString(jsonOrString("null")); got != "null" {
		t.Errorf(`expected "null" to round-trip, got %q`, got)
	}
}

// json.Unmarshal rejects trailing content, which is what keeps "42 43" from being sent as the number
// 42 with "43" silently dropped. This asserts that rather than assuming it, because the equivalent on
// the CloudFormation side needs an explicit Jackson flag to get the same behaviour -- so it is a real
// difference between the two implementations, not something to take for granted.
func TestContextVariableValueDoesNotTruncate(t *testing.T) {
	for _, in := range []string{"42 43", "true false", "{} {}", "[1] [2]"} {
		got := jsonOrString(in)
		s, ok := got.(string)
		if !ok || s != in {
			t.Errorf("input %q was not kept whole: got %#v", in, got)
		}
	}
}

// The documented LIMIT, pinned rather than left implicit. A config that writes a structured value with
// spacing gets the compact form back, and Terraform compares its own bytes against that and shows a
// diff. It cannot be fixed here: Read refreshes from the API with no config value in scope to match the
// original spacing against. The attribute description therefore says to write structured values
// compactly (or use jsonencode, which always does).
//
// If someone later makes this round-trip properly, this test fails and the description needs updating
// with it.
func TestStructuredValuesNormaliseToCompact(t *testing.T) {
	for _, tc := range []struct{ written, want string }{
		{`{"a": 1, "b": 2}`, `{"a":1,"b":2}`},
		{`[1, 2]`, `[1,2]`},
		// Key order normalises too, which is the half that IS a fix: the service is free to return a
		// Document's keys in any order, and without normalisation that alone would report drift.
		{`{"b":2,"a":1}`, `{"a":1,"b":2}`},
	} {
		if got := documentToString(jsonOrString(tc.written)); got != tc.want {
			t.Errorf("wrote %q: expected %q, got %q", tc.written, tc.want, got)
		}
	}

	// Scalars and plain strings are unaffected, which is what keeps the limit narrow enough to
	// document rather than a reason to stop interpreting JSON at all.
	for _, unaffected := range []string{"42", "true", "gold-tier", `"42"`} {
		if got := documentToString(jsonOrString(unaffected)); got != unaffected {
			t.Errorf("scalar %q should be untouched, got %q", unaffected, got)
		}
	}
}

// Asserts what goes ON THE WIRE, not the Go type that carries it. That distinction is the point: this
// test previously required a float64 for "42", which passed while silently truncating every
// high-precision decimal. The Go representation is an implementation detail (json.Number since
// UseNumber); what the service receives is the contract.
func TestContextVariableValueParsesJSON(t *testing.T) {
	for _, tc := range []struct{ in, wire, describe string }{
		{"42", `42`, "a bare number, not a quoted string"},
		{"true", `true`, "a boolean"},
		{`{"a":1}`, `{"a":1}`, "an object"},
		{`[1,2]`, `[1,2]`, "an array"},
		{`"42"`, `"42"`, "quoting forces the string 42"},
		{"gold-tier", `"gold-tier"`, "plain text is a string"},
	} {
		b, err := json.Marshal(jsonOrString(tc.in))
		if err != nil {
			t.Errorf("%q: marshal failed: %v", tc.in, err)
			continue
		}
		if string(b) != tc.wire {
			t.Errorf("%q should be sent as %s (%s), got %s", tc.in, tc.wire, tc.describe, b)
		}
	}
}

// The request body must be stable across applies. Go randomises map iteration order, so without the
// sort a no-op apply would produce a different body every time -- which makes request logs useless
// for telling a real change from noise.
func TestContextVariablesBodyIsSorted(t *testing.T) {
	m := &deploymentModel{ContextVariables: map[string]types.String{
		"zeta":  types.StringValue("1"),
		"alpha": types.StringValue("2"),
		"mid":   types.StringValue("3"),
	}}
	want := []string{"alpha", "mid", "zeta"}
	for attempt := 0; attempt < 20; attempt++ {
		body := m.contextVariablesBody()
		if len(body) != len(want) {
			t.Fatalf("expected %d entries, got %d", len(want), len(body))
		}
		for i, key := range want {
			got := body[i].(map[string]any)["key"]
			if got != key {
				t.Fatalf("entry %d: expected key %q, got %q", i, key, got)
			}
		}
	}
}

// Both collections must serialise to an empty array rather than nil: the deploy handler requires the
// keys to be present, and it is what makes removing every value from a config actually clear them
// rather than leaving the previous set in place.
func TestEmptyCollectionsSerialiseAsArraysNotNull(t *testing.T) {
	m := &deploymentModel{}
	if got := m.contextVariablesBody(); got == nil || len(got) != 0 {
		t.Errorf("expected an empty non-nil slice for contextVariables, got %#v", got)
	}
	if got := m.analyticsTagsBody(); got == nil || len(got) != 0 {
		t.Errorf("expected an empty non-nil slice for analyticsTags, got %#v", got)
	}
	body := m.deployBody()
	if _, ok := body["contextVariables"]; !ok {
		t.Error("deployBody must always carry contextVariables")
	}
	if _, ok := body["analyticsTags"]; !ok {
		t.Error("deployBody must always carry analyticsTags")
	}
	// The retired name must be gone: upstream renamed the resource (contextAttributes.smithy ->
	// contextVariables.smithy) and the old key is no longer read.
	if _, stale := body["contextAttributes"]; stale {
		t.Error("deployBody still sends the retired contextAttributes key")
	}
}

func TestAnalyticsTagsBodyUsesLabelObjects(t *testing.T) {
	m := &deploymentModel{AnalyticsTags: []types.String{
		types.StringValue("checkout"), types.StringValue("retention"),
	}}
	body := m.analyticsTagsBody()
	if len(body) != 2 {
		t.Fatalf("expected 2 tags, got %d", len(body))
	}
	if got := body[0].(map[string]any)["label"]; got != "checkout" {
		t.Errorf(`expected label "checkout", got %q`, got)
	}
}
