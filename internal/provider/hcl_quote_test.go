// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import "testing"

func TestHCLQuote(t *testing.T) {
	for in, want := range map[string]string{
		`a"b`:             `"a\"b"`,
		`${x}`:            `"$${x}"`,
		`%{y}`:            `"%%{y}"`,
		"line\nnext":      `"line\nnext"`,
		`$5`:              `"$5"`,
		`back\slash`:      `"back\\slash"`,
		"tab\there":       `"tab\there"`,
		"bell\x07":        `"bell\u0007"`,
		"Réponses à tout": `"Réponses à tout"`,
	} {
		if got := hclQuote(in); got != want {
			t.Errorf("hclQuote(%q) = %s, want %s", in, got, want)
		}
	}
	if got := hclList([]string{"en-US", "fr-CA"}); got != `["en-US", "fr-CA"]` {
		t.Errorf("hclList = %s", got)
	}
	for want, names := range map[string][]string{
		"`a`":              {"a"},
		"`a` and `b`":      {"a", "b"},
		"`a`, `b` and `c`": {"a", "b", "c"},
	} {
		if got := joinAttrNames(names); got != want {
			t.Errorf("joinAttrNames(%v) = %s, want %s", names, got, want)
		}
	}
}
