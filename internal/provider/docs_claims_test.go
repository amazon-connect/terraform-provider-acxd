// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// These tests exist because the documentation was wrong three times in two days, in ways no other
// test could see: the provider compiled, the suite passed, and the prose simply lied.
//
// - `language_settings[].region` advertised an `eu` the service had deleted.
// - `acxd_workspace` told users a workspace needed two applies, months after per-resource
// `workspace_id` made it one — and in the same paragraph, that the provider block must carry a
// `workspace_id` (it need not) and that the result was a "peer" (workspaces are flat).
// - `acxd_flow.flow_id` forced replacement without saying so anywhere.
//
// Every one was found by a human reading the rendered page. That is not a process. What follows
// mechanises the parts that CAN be mechanised — the claims that must agree with the schema — so the
// build catches them instead of a reviewer.
//
// WHAT THIS CANNOT DO, stated so nobody mistakes a green suite for a correct manual. Claims about the
// SERVICE ("the API never returns the value", "a developer token gets 401 on POST /sdk/flows") are not
// checkable from here at all; they need live probes and they age silently. Those are audited by hand.

// resourceDocPages reads docs/resources once and returns page contents keyed by resource-type name
// (the file name without `.md`).
//
// Enumerating the directory rather than joining a name onto a path is deliberate. The names here come
// from parsing this package's own Go source, so nothing untrusted reaches a file path — but
// `os.ReadFile(filepath.Join(..., n+".md"))` is a path built from a variable, and static analysis (gosec G304) flagged
// exactly that at two call sites as CWE-22 path traversal. The rule is right about the shape and
// wrong about the risk, and the honest way to settle that is to stop constructing paths from values
// rather than to annotate the warning away: a reader should not have to reconstruct why a
// path-traversal finding was dismissed. Reading the directory once is also fewer syscalls than one
// open per resource type.
func resourceDocPages(t *testing.T) map[string]string {
	t.Helper()
	dir := filepath.Join("..", "..", "docs", "resources")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("cannot read %s: %v", dir, err)
	}
	pages := make(map[string]string, len(entries))
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".md") {
			continue
		}
		// gosec G304 flags any os.ReadFile whose path is not a literal. The premise of the rule is
		// an attacker-controlled path, and there is none here: `name` comes from os.ReadDir on a fixed directory inside this repository.
		// Worth knowing why the repo's own gosec job stays green on the same line -- gosec does not
		// scan _test.go files unless it is passed -tests, and semgrep's copy of the rule has no such
		// exclusion. So this is suppressed on the authority of the tool that owns the rule.
		//
		// The directive MUST be the last line before the call: semgrep only honours nosemgrep on the
		// line immediately above the finding, or trailing on the same line. Placing it at the top of
		// this comment did nothing and the finding stayed in the report.
		// nosemgrep: gosec.G304-1
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("cannot read %s: %v", name, err)
		}
		pages[strings.TrimSuffix(name, ".md")] = string(b)
	}
	// A silently empty map would make every caller's loop a no-op, and these tests exist precisely
	// because a documentation check that checks nothing is indistinguishable from a passing one.
	if len(pages) == 0 {
		t.Fatalf("no .md pages found in %s", dir)
	}
	return pages
}

// docAttrDescription returns an attribute's FULL rendered description: the bullet line plus every
// continuation line up to the next bullet or heading.
//
// Single-line matching is not sufficient and quietly under-reports. terraform-plugin-docs renders a
// multi-paragraph MarkdownDescription as one bullet followed by loose paragraphs, so a warning in the
// second paragraph is invisible to `^- \`attr\`.*warning`. The first version of this check reported two
// false gaps for exactly that reason.
func docAttrDescription(docText, attr string) string {
	lines := strings.Split(docText, "\n")
	head := regexp.MustCompile(`^- \x60` + regexp.QuoteMeta(attr) + `\x60 \(`)
	next := regexp.MustCompile(`^- \x60\w+\x60 \(|^#{1,4} |^---`)
	for i, l := range lines {
		if !head.MatchString(l) {
			continue
		}
		out := []string{l}
		for _, n := range lines[i+1:] {
			if next.MatchString(n) {
				break
			}
			out = append(out, n)
		}
		return strings.Join(out, "\n")
	}
	return ""
}

// resourceTypeNames maps a resource source file to the Terraform type name(s) it registers, so a doc
// page can be located exactly. Guessing from the filename does not work — resource_build.go registers
// `acxd_application_build`, resource_kb_document.go registers `acxd_knowledge_base_document`, and
// resource_context_variable.go registers TWO names because of the deprecated alias.
func resourceTypeNames(t *testing.T) map[string][]string {
	t.Helper()
	files, err := filepath.Glob("resource_*.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`ProviderTypeName \+ "_(\w+)"`)
	out := map[string][]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			out[f] = append(out[f], m[1])
		}
	}
	if len(out) == 0 {
		t.Fatal("found no resource files; this check would pass vacuously")
	}
	return out
}

// attributeBlocks returns each schema attribute declared as `"name": schema.XAttribute{...}` mapped
// to the source of that composite literal's own fields: its NestedObject is left out, because every
// nested attribute is a declaration of its own with its own entry, and comments are left out too.
//
// It is found by parsing the file, not by a character window. The window this replaced cut every
// declaration at 800 characters, so a description long enough pushed the attribute's
// RequiresReplace past the cut, and TestDocsWarnAboutForcedReplacement went on passing because other
// attributes still counted. It had already hidden two acxd_application_build attributes and the
// live-sync build's language_codes that way, one more paragraph in acxd_flow.flow_id's description
// would hide flow_id too, and it had lent nested attributes the length validators of their
// siblings. The parsed literal ends where the declaration ends, however long its
// description grows, and printing the nodes without comments keeps a comment that merely names a
// modifier from counting as one. A name declared twice in one file keeps its last declaration, as
// the window did.
func attributeBlocks(t *testing.T, src string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("cannot parse resource source: %v", err)
	}
	out := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		key, ok := kv.Key.(*ast.BasicLit)
		if !ok || key.Kind != token.STRING {
			return true
		}
		lit, ok := kv.Value.(*ast.CompositeLit)
		if !ok {
			return true
		}
		sel, ok := lit.Type.(*ast.SelectorExpr)
		if !ok || !strings.HasSuffix(sel.Sel.Name, "Attribute") {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "schema" {
			return true
		}
		name, err := strconv.Unquote(key.Value)
		if err != nil {
			return true
		}
		var b strings.Builder
		for _, e := range lit.Elts {
			if field, ok := e.(*ast.KeyValueExpr); ok {
				if id, ok := field.Key.(*ast.Ident); ok && id.Name == "NestedObject" {
					continue
				}
			}
			if err := printer.Fprint(&b, fset, e); err != nil {
				t.Fatalf("cannot print the %s declaration: %v", name, err)
			}
			b.WriteString("\n")
		}
		out[name] = b.String()
		return true
	})
	return out
}

// An attribute that forces replacement MUST say so where a user will read it.
//
// This is the sharpest documentation defect available in a Terraform provider: the plan output says
// "must be replaced" and, if the docs never warned, the operator learns what that destroys by doing it.
// For `acxd_flow.flow_id` the blast radius is real — a flow is referenced by id from
// `application.settings.default_flows` and from other flows' nodes, and the
// service does not rewrite those strings.
//
// A resource-level "Replaced when `x` changes" counts: `acxd_application_build` says it there, which is
// the right place for a resource whose entire purpose is to be replaced.
func TestDocsWarnAboutForcedReplacement(t *testing.T) {
	pages := resourceDocPages(t)
	warns := regexp.MustCompile(`(?i)ForceNew|replace|recreat|destroy`)
	checked := 0
	seen := map[string]bool{}
	var gaps []string

	for file, names := range resourceTypeNames(t) {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		var forced []string
		for attr, seg := range attributeBlocks(t, src) {
			if strings.Contains(seg, "RequiresReplace") || strings.Contains(seg, "listRequiresReplace") {
				forced = append(forced, attr)
			}
		}
		for _, n := range names {
			doc, ok := pages[n]
			if !ok {
				continue // not every registered name has a page (aliases may share one)
			}
			resourceLevel := regexp.MustCompile(`Replaced when \x60?(\w+)`).FindAllStringSubmatch(doc, -1)
			for _, attr := range forced {
				checked++
				seen["acxd_"+n+"."+attr] = true
				if warns.MatchString(docAttrDescription(doc, attr)) {
					continue
				}
				atResourceLevel := false
				for _, m := range resourceLevel {
					if m[1] == attr {
						atResourceLevel = true
					}
				}
				if !atResourceLevel {
					gaps = append(gaps, "acxd_"+n+"."+attr)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("checked no attributes; the plan-modifier detection is broken and this is a false pass")
	}
	// checked > 0 does not show that any one attribute was checked: an extraction that loses one
	// declaration still checks the rest, so losing one fails nothing. These are known to force
	// replacement, and flow_id, whose long description is the likeliest to be lost, is among them.
	for _, want := range []string{"acxd_flow.flow_id", "acxd_flow.nodes_json", "acxd_flow.slot_types"} {
		if !seen[want] {
			t.Errorf("%s forces replacement but this check never examined it: the declaration "+
				"extraction is losing attributes", want)
		}
	}
	if len(gaps) > 0 {
		t.Errorf("%d attribute(s) force replacement but their documentation never says so. A user "+
			"discovers this from a destroy in a plan they did not expect:\n  %s\n"+
			"(checked %d replacement-forcing attributes)",
			len(gaps), strings.Join(gaps, "\n  "), checked)
	}
}

// A documented maximum length must match the validator that enforces it.
//
// Both directions are wrong in the same way: a doc that says 4000 where the validator says 1000 sends
// users into a rejection they were told would not happen, and a doc that says 1000 where the validator
// allows 4000 makes them work around a limit that is not there.
//
// Only checks attributes whose description states a number AND which carry a stringMaxLen — a
// description may legitimately mention the service's limit for a field this provider does not bound.
func TestDocumentedMaxLengthsMatchValidators(t *testing.T) {
	docNum := regexp.MustCompile(`(?i)max(?:imum)?\s+(\d{2,5})\s+char|(\d{2,5})\s*[-–]\s*(\d{2,5})\s+char|,\s*(\d{2,5})\s+char`)
	codeMax := regexp.MustCompile(`stringMaxLen\((\d+)\)`)
	pages := resourceDocPages(t)
	checked := 0
	var bad []string

	for file, names := range resourceTypeNames(t) {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		blocks := attributeBlocks(t, string(b))
		for _, n := range names {
			doc, ok := pages[n]
			if !ok {
				continue
			}
			for attr, seg := range blocks {
				cm := codeMax.FindStringSubmatch(seg)
				if cm == nil {
					continue // no length validator: nothing to contradict
				}
				desc := docAttrDescription(doc, attr)
				dm := docNum.FindStringSubmatch(desc)
				if dm == nil {
					continue // description states no number
				}
				// the last non-empty capture is the maximum in every alternative above
				var docVal string
				for i := len(dm) - 1; i >= 1; i-- {
					if dm[i] != "" {
						docVal = dm[i]
						break
					}
				}
				checked++
				want, _ := strconv.Atoi(cm[1])
				got, _ := strconv.Atoi(docVal)
				if want != got {
					bad = append(bad, "acxd_"+n+"."+attr+": docs say "+docVal+", validator enforces "+cm[1])
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("compared no length claims; the extraction is broken and this is a false pass")
	}
	if len(bad) > 0 {
		t.Errorf("%d documented length(s) disagree with the validator that enforces them:\n  %s\n"+
			"(compared %d length claims)", len(bad), strings.Join(bad, "\n  "), checked)
	}
}
