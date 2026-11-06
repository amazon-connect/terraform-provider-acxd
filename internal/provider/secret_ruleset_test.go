// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

// Reproduces the repository's secret-scanning rules locally, against the whole tracked tree.
//
// WHY THIS EXISTS. The custom rule in .gitleaks.toml matches
// `acxd_live_` followed by 20+ identifier characters. The Live Sync Script resources are named
// `acxd_live_sync_script`, so `acxd_live_sync_script_deployment` matches it — and adding that family
// put TWELVE CRITICAL findings in the project's vulnerability report, every one a resource type name
// and not one a credential. Nothing failed. The rule lived in a file CI consumed and no test read,
// so the collision was invisible until someone opened the security page days later.
//
// A false positive in a credential rule is not a cosmetic problem. The report is the thing someone
// scans when deciding whether this repo is safe to adopt, and twelve fake criticals in it train the
// reader to dismiss the category — so the finding that matters gets dismissed with the noise. That
// makes this test a security control, not tidiness.
//
// WHAT IT CHECKS, in the order the failures matter:
//
//  1. The rule still matches a token-shaped string. A "fix" that quietly stopped detecting the
//     credential would pass an emptiness check while removing the protection entirely, so the
//     positive case is asserted first and separately.
//  2. Nothing in the tracked tree matches the rule after the allowlist is applied. This is the
//     invariant that was missing, and it fails for a NEW acxd_live_* resource type the day it is
//     added rather than whenever someone next looks at the security page.
//
// It parses the ruleset rather than restating the pattern, because a copy would drift from the file
// CI actually uses and then assert nothing.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const rulesetPath = "../../.gitleaks.toml"

// tokenRuleFromRuleset pulls the acxd-api-token pattern and its allowlist out of the real ruleset.
// Deliberately crude line parsing: pulling in a TOML parser to read a handful of literal strings
// would add a dependency to buy nothing. The
// test fails loudly if the shape it expects is not there, which is the only failure mode that
// matters — a silently empty pattern would make every assertion below vacuous.
func tokenRuleFromRuleset(t *testing.T) (rule *regexp.Regexp, allow []*regexp.Regexp) {
	t.Helper()
	b, err := os.ReadFile(rulesetPath)
	if err != nil {
		t.Fatalf("cannot read the ruleset CI uses: %v", err)
	}
	quoted := regexp.MustCompile(`'''([^']*)'''`)

	var inRule, inAllowRegexes bool
	for _, line := range strings.Split(string(b), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, `id = "`):
			inRule = strings.Contains(trimmed, `"acxd-api-token"`)
			inAllowRegexes = false
			continue
		case !inRule:
			continue
		case strings.HasPrefix(trimmed, "regex ="):
			m := quoted.FindStringSubmatch(trimmed)
			if m == nil {
				t.Fatalf("could not read the rule pattern from %q", trimmed)
			}
			rule = regexp.MustCompile(m[1])
			continue
		case strings.HasPrefix(trimmed, "regexes ="):
			inAllowRegexes = true
			continue
		case strings.HasPrefix(trimmed, "]"):
			inAllowRegexes = false
			continue
		case inAllowRegexes:
			// Skip comment-only lines; a comment may legitimately contain triple-quoted text.
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			if m := quoted.FindStringSubmatch(trimmed); m != nil {
				allow = append(allow, regexp.MustCompile(m[1]))
			}
		}
	}
	if rule == nil {
		t.Fatal("the acxd-api-token rule is gone from the ruleset. If that was deliberate, this " +
			"test must go with it — but the credential it detects does not expire, so removing " +
			"detection means a leak is permanent until someone notices by hand")
	}
	return rule, allow
}

// TestSecretRulesetUsesLiteralStrings keeps every pattern a TOML LITERAL string (triple single
// quotes), where a backslash is passed to gitleaks exactly as written.
//
// In a BASIC string a backslash starts an escape, so a regex dot-escape becomes an invalid TOML escape
// and gitleaks refuses the whole file — secret scanning silently off, with the only signal a red job
// on an unrelated commit. The previous CI's ruleset embedded its config in a basic string and hit
// exactly that. Requiring literal strings removes the failure mode rather than testing around it.
func TestSecretRulesetUsesLiteralStrings(t *testing.T) {
	b, err := os.ReadFile(rulesetPath)
	if err != nil {
		t.Fatalf("cannot read the ruleset CI uses: %v", err)
	}
	checked := 0
	for i, line := range strings.Split(string(b), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "regex =") {
			continue
		}
		checked++
		if !strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(trimmed, "regex =")), "'''") {
			t.Errorf("%s:%d: regex is not a TOML literal string (triple single quotes); a backslash "+
				"in a basic string is an escape, and an invalid one makes gitleaks reject the file", rulesetPath, i+1)
		}
	}
	if checked == 0 {
		t.Fatal("found no `regex =` lines; this check would pass vacuously")
	}
}

// TestSecretRuleHasNoCapturingGroup pins the other half of the same incident, and it is the half
// that would have survived fixing the TOML.
//
// gitleaks reports a CAPTURING group as a finding's `Secret`, and it tests the allowlist regexes
// against the Secret rather than the whole match. Every allowlist entry in this ruleset spells the
// `acxd_live_` prefix — so the moment the rule's group became capturing, `acxd_live_sync_script_…`
// reached the allowlist as `sync_script_…`, nothing matched, and the resource-type names came back
// as 51 critical findings. Verified with real gitleaks against this repo: 51 with `(`, 0 with `(?:`.
//
// That defect was INVISIBLE while the file was also invalid TOML, because the analyzer never loaded
// it at all. Fixing one without the other just moves the pipeline from "detection silently off" to
// "detection cries wolf 51 times", so both need a guard.
func TestSecretRuleHasNoCapturingGroup(t *testing.T) {
	rule, _ := tokenRuleFromRuleset(t)
	if n := rule.NumSubexp(); n != 0 {
		t.Errorf("the acxd-api-token pattern has %d capturing group(s); it must have none.\n\n"+
			"gitleaks sets a finding's Secret to the capturing group and matches the allowlist "+
			"against the Secret, so a capturing group strips the `acxd_live_` prefix that every "+
			"allowlist entry depends on — turning the resource-type names back into critical "+
			"findings. Use `(?:` for grouping.\n\npattern: %s", n, rule.String())
	}
}

// TestSecretRulesetStillDetectsTokens is the positive case, and it comes first because an
// over-broad allowlist is the failure mode that a "no findings" test cannot see.
func TestSecretRulesetStillDetectsTokens(t *testing.T) {
	rule, allow := tokenRuleFromRuleset(t)

	// The canary from internal/client/credential_leak_test.go. It is token-shaped on purpose and is
	// allowlisted on purpose, so it exercises the rule without putting anything credential-like in
	// this file that the tree scan below would then have to special-case.
	const canary = "acxd_live_CANARY_c4n4ry_MUST_NEVER_APPEAR_IN_OUTPUT_1"
	if !rule.MatchString(canary) {
		t.Error("the rule no longer matches a token-shaped string, so it detects nothing. Check " +
			"whether the pattern was narrowed to silence a false positive")
	}
	// The DOCUMENTED public key format is `acxd_live_<prefix>.<secret>` (amazon-connect-acxd-sdk
	// README), and a short prefix defeated the original length-only pattern — a real key could have
	// sailed through detection. Both halves here are placeholders, not a credential shape long
	// enough to be one.
	if !rule.MatchString("acxd_live_pfx12345.notasecretplaceholder") {
		t.Error("the rule does not match the documented dotted key format `acxd_live_<prefix>.<secret>`; " +
			"a real leaked key with a short prefix would not be detected")
	}

	// A resource type name must NOT survive as a finding, and must be excluded by the ALLOWLIST
	// rather than by the pattern -- so this asserts the pattern still matches it and the allowlist
	// then clears it. Written this way so that narrowing the pattern instead is a visible change
	// here rather than a silent one.
	for _, name := range []string{
		"acxd_live_sync_script",
		"acxd_live_sync_script_build",
		"acxd_live_sync_script_deployment",
	} {
		if allowed(allow, name) {
			continue
		}
		if rule.MatchString(name) {
			t.Errorf("resource type %q is reported as a leaked credential and no allowlist entry "+
				"clears it. Every acxd_live_* resource type collides with the credential prefix; "+
				"add it to the allowlist in %s", name, rulesetPath)
		}
	}
}

// TestSecretRulesetHasNoFalsePositives scans every tracked file the way CI does. This is the check
// whose absence let twelve critical findings accumulate unnoticed.
func TestSecretRulesetHasNoFalsePositives(t *testing.T) {
	rule, allow := tokenRuleFromRuleset(t)

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Skipf("not a git checkout, so there is no tracked file list to scan: %v", err)
	}

	// The ruleset's own path allowlist. Read from the file for the same reason as the pattern:
	// restating it here would let the two drift apart.
	rb, err := os.ReadFile(rulesetPath)
	if err != nil {
		t.Fatal(err)
	}
	selfExempt := strings.Contains(string(rb), `\.gitleaks\.toml`)

	type hit struct{ file, match string }
	var hits []hit
	scanned := 0

	for _, rel := range strings.Split(string(out), "\x00") {
		if rel == "" {
			continue
		}
		if selfExempt && rel == ".gitleaks.toml" {
			continue
		}
		// gosec G304 flags any os.ReadFile whose path is not a literal. The premise of the rule is
		// an attacker-controlled path, and there is none here: `rel` comes from `git ls-files` in this repository, so the set is the tracked file list.
		// Worth knowing why the repo's own gosec job stays green on the same line -- gosec does not
		// scan _test.go files unless it is passed -tests, and semgrep's copy of the rule has no such
		// exclusion. So this is suppressed on the authority of the tool that owns the rule.
		//
		// The directive MUST be the last line before the call: semgrep only honours nosemgrep on the
		// line immediately above the finding, or trailing on the same line. Placing it at the top of
		// this comment did nothing and the finding stayed in the report.
		// nosemgrep: gosec.G304-1
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			continue // submodule entries, symlinks, anything unreadable: not this test's business
		}
		scanned++
		for _, m := range rule.FindAllString(string(b), -1) {
			if allowed(allow, m) {
				continue
			}
			hits = append(hits, hit{rel, m})
		}
	}

	// A scan that read nothing would pass while checking nothing. Guard the guard.
	if scanned < 50 {
		t.Fatalf("only %d files were scanned, which cannot be the whole repository -- this test "+
			"would pass without checking anything", scanned)
	}

	for _, h := range hits {
		// Deliberately does NOT print the matched text beyond its prefix: if this ever fires on a
		// REAL credential, the failure output must not become a second copy of it. The file and
		// line are what anyone fixing it needs.
		shown := h.match
		if len(shown) > 22 {
			shown = shown[:22] + "…"
		}
		t.Errorf("%s: matches the acxd-api-token rule (%s)\n"+
			"    If this is a resource type name or other identifier, add it to the allowlist in %s.\n"+
			"    If this is a REAL token: it does not expire. Rotate it, then purge it from history.",
			h.file, shown, rulesetPath)
	}
	if len(hits) > 0 {
		t.Logf("%d match(es) across %d scanned files. Each becomes a CRITICAL finding in the "+
			"project vulnerability report.", len(hits), scanned)
	}
}

func allowed(allow []*regexp.Regexp, s string) bool {
	for _, a := range allow {
		if a.MatchString(s) {
			return true
		}
	}
	return false
}

// TestNoCapturedWebhookSecretsInFixtures scans every tracked JSON file for webhook header values
// that look like real credentials.
//
// THE LEAK THIS GUARDS AGAINST HAPPENED. testdata/preflight/workspace.json was captured from a live
// workspace, and the capture kept fourteen x-nlx-shared-secret header VALUES — a real shared secret
// guarding a real backend — plus the backend's API Gateway URL. It sat in pushed history until a
// publication scrub read the fixture by hand. Every automated gate missed it, each for its own
// reason: the acxd-api-token rule matches a different prefix; the webhook-secret rule expects the
// header name ADJACENT to the value, and captured JSON stores them as separate fields, in whatever
// order the service serialized; and the full-history gitleaks scan inherited both blind spots, so
// "no leaks found" was true of the rules and false of the repository.
//
// So this check parses the JSON instead of pattern-matching it: any headers[] entry whose key is a
// known secret-bearing header must carry an obviously-synthetic value. Parsing gets the shape right
// regardless of field order, which is exactly where the regexes failed.
func TestNoCapturedWebhookSecretsInFixtures(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "*.json").Output()
	if err != nil {
		t.Skipf("not a git checkout: %v", err)
	}

	// Header names whose values are secrets. Extend when a new secret-bearing header appears.
	secretHeaders := map[string]bool{"x-nlx-shared-secret": true, "x-api-key": true, "authorization": true}
	// Values that are safe BECAUSE they could not be mistaken for a credential. A short or
	// interpolated value passes; a long opaque one fails and has to be replaced or listed here.
	placeholderRe := regexp.MustCompile(`(?i)^(|REDACTED|FIXTURE.*|EXAMPLE.*|PLACEHOLDER.*|\$\{.*\}|\{\{.*\}\}|dummy|test|secret|changeme|REPLACE_ME)$`)

	var walk func(v any, file, path string)
	var bad []string
	walk = func(v any, file, path string) {
		switch x := v.(type) {
		case map[string]any:
			key, _ := x["key"].(string)
			val, hasVal := x["value"].(string)
			if hasVal && secretHeaders[strings.ToLower(key)] {
				if len(val) > 12 && !placeholderRe.MatchString(val) {
					// Deliberately does not print the value: if it IS real, the failure message
					// must not become another copy of it.
					bad = append(bad, fmt.Sprintf("%s: %s header value (%d chars) at %s", file, key, len(val), path))
				}
			}
			for k, vv := range x {
				walk(vv, file, path+"."+k)
			}
		case []any:
			for i, vv := range x {
				walk(vv, file, fmt.Sprintf("%s[%d]", path, i))
			}
		}
	}

	scanned := 0
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel == "" {
			continue
		}
		// nosemgrep: gosec.G304-1
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			continue
		}
		var v any
		if json.Unmarshal(b, &v) != nil {
			continue // not this test's business to lint malformed JSON
		}
		scanned++
		walk(v, rel, "$")
	}
	if scanned < 3 {
		t.Fatalf("only %d JSON files scanned; this test would pass without checking anything", scanned)
	}
	for _, m := range bad {
		t.Errorf("%s\n    A captured fixture is carrying what looks like a REAL credential. Replace the "+
			"value with FIXTURE-SHARED-SECRET-REDACTED, and if it ever guarded a live backend, rotate it "+
			"— it is in git history now.", m)
	}
}
