// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The platform was renamed from NLX to ACXD, and this test is what makes that rename finished
// rather than mostly-finished.
//
// It exists because the rename was declared done while seven user-facing strings still said "NLX",
// and none of them were reachable by reading the diff: they were a diagnostic summary
// ("Invalid NLX provider configuration"), a "this is a bug in the NLX provider" internal error, and
// five schema descriptions that only surface on a rendered Registry page. A grep for NLX returns
// hundreds of legitimate hits — the legacy env-var names, the `NLX.` wire prefix, the Smithy package
// name — so the signal was buried and stayed buried.
//
// SCOPE: STRING LITERALS ONLY, via the AST. Comments are deliberately exempt. Prose explaining what
// the service used to be called, why `NLX.` is on the wire, or which ticket tracked a rename is
// correct and should not be rewritten by a search-and-replace — the whole reason the earlier pass
// missed real bugs is that it had to be done by eye against that noise. What a user sees is a
// string literal; that is what this checks.
func TestRenameToACXD_NoNLXInUserFacingStrings(t *testing.T) {
	// Legitimate occurrences. Each is a real wire-level or historical identifier, not prose:
	//
	// NLX_… pre-rename env var names, still honoured with a deprecation warning
	// NLX.… the defaultFlows key prefix the live the service service actually returns
	// x-nlx-… a real HTTP header name in the insurance agent's webhooks
	//
	// The dot is optionally ESCAPED because a Go regex literal quoting the wire token writes it
	// that way — `:NLX\.Context\}` in preflight.go. The first version of this allowlist matched
	// only the unescaped spelling, so it flagged code that was quoting the service's own
	// vocabulary correctly.
	allowed := regexp.MustCompile(`NLX_|NLX\\?\.|x-nlx-|nlx-shared-secret`)

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	clientFiles, err := filepath.Glob("../client/*.go")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, clientFiles...)

	var offenders []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue // test fixtures may name the old world freely
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, f, nil, 0) // 0 == do not retain comments
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if !strings.Contains(lit.Value, "NLX") {
				return true
			}
			// Strip every allowed form, then ask whether any NLX survives. Checking the
			// residue rather than "does it match" is what catches a literal that mixes a
			// legitimate identifier with stale prose in one string.
			if strings.Contains(allowed.ReplaceAllString(lit.Value, ""), "NLX") {
				offenders = append(offenders,
					fset.Position(lit.Pos()).String()+": "+truncate(lit.Value, 120))
			}
			return true
		})
	}

	if len(offenders) > 0 {
		t.Errorf("%d string literal(s) still say NLX where a user will read it. The platform is "+
			"ACXD; rename these, or add the form to the allowlist above with a reason if it is a "+
			"real wire-level identifier:\n  %s",
			len(offenders), strings.Join(offenders, "\n  "))
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// The same check for MARKDOWN and TEMPLATES, because the Go-literal scan above was too narrow and a
// stale name survived in the most visible text in the project.
//
// `templates/index.md.tmpl` is the hand-written Registry landing page, and it still said:
//
//	page_title: "NLX Provider"
//	# NLX Provider
//	The NLX provider manages resources in the Amazon Connect ACXD Platform SDK
//
// That is the page title, the H1 and the opening sentence — the first three things a reader sees —
// and no Go literal was involved, so TestRenameToACXD_NoNLXInUserFacingStrings could never have
// caught it. Found only because someone read the docs.
//
// docs/ is GENERATED, so the template is the file that matters; docs/ is scanned too, to catch a
// hand-edit that `make docs` has not yet overwritten.
func TestRenameToACXD_NoNLXInDocs(t *testing.T) {
	// Wider than the Go allowlist, because docs legitimately quote wire values a user will type:
	//
	// NLX.Variable / NLX.System / NLX.Context / NLX.AlphaNumeric / NLX.Date / NLX.Text /
	// NLX.Number / NLX.Secret / NLX.Local the flow JSON's own namespaces
	// x-nlx-shared-secret a real header in the example agent
	// nlx_live_ the beta token prefix (acxd_live_ /prod)
	// nlx_<type> the PRE-RENAME resource types, quoted by the state
	// migration script explaining what it migrates FROM
	// nlx-live-snapshot / nlx-docs real script and directory names
	// formerly NLX / nlx.ai the platform's actual history and vendor
	allowed := regexp.MustCompile(
		// `NLX\.` on its own is the beta defaultFlows key PREFIX, quoted as-is next to `ACXD.`
		// (and as `NLX.*`), so the trailing letter the first version required is not always there.
		`NLX\.[A-Za-z*]*|x-nlx-|nlx-shared-secret|` +
			`nlx_live_|nlx_[a-z_]+|nlx-live-snapshot|formerly NLX|nlx\.ai`)

	var paths []string
	for _, pat := range []string{"../../templates/*.tmpl", "../../docs/*.md", "../../docs/*/*.md"} {
		found, err := filepath.Glob(pat)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, found...)
	}
	if len(paths) == 0 {
		t.Fatal("globbed no docs or templates; the paths are wrong and this test is passing vacuously")
	}

	var offenders []string
	for _, f := range paths {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if !strings.Contains(line, "NLX") && !strings.Contains(line, "nlx") {
				continue
			}
			// Strip every legitimate form, then ask whether a bare name survives. Checking the
			// residue catches a line that mixes a real wire value with stale prose.
			if residue := allowed.ReplaceAllString(line, ""); strings.Contains(residue, "NLX") {
				offenders = append(offenders, f+":"+itoa(i+1)+": "+truncate(strings.TrimSpace(line), 100))
			}
		}
	}
	if len(offenders) > 0 {
		t.Errorf("%d documentation line(s) still call the platform NLX where a reader will see it. "+
			"The product is ACXD; fix the TEMPLATE (docs/ is generated) or add the form to the "+
			"allowlist above with a reason:\n  %s", len(offenders), strings.Join(offenders, "\n  "))
	}
}

// No contributor's username may reach the published provider — code, docs, templates or examples.
//
// WHY THIS IS NOT A HARDCODED DENYLIST. Writing the offending alias into a test would put the very
// string we are removing back into the repository, permanently, in a file whose whole purpose is to
// keep it out. So the check derives the forbidden term from the ENVIRONMENT it runs in: whoever runs
// the suite is checked against their own username. That generalises — it catches the next
// contributor's alias too, not just the one that prompted it — and it embeds nothing.
//
// The trigger was real: 2433 occurrences of a maintainer's Amazon alias across examples, plus 56 in
// Go comments and 15 in generated docs, because the test agent had been named after them. Personal
// identifiers in published documentation are a privacy problem and they date the artifact.
//
// SKIPS RATHER THAN PASSES when $USER is unusable, and says so. A username of "root", "runner" or ""
// (CI, containers) would either match everything or nothing; asserting against it would be theatre.
func TestNoContributorUsernameInPublishedFiles(t *testing.T) {
	user := strings.TrimSpace(os.Getenv("USER"))
	if user == "" {
		user = strings.TrimSpace(os.Getenv("LOGNAME"))
	}
	// Too short to be a meaningful token, or a generic build identity: no useful assertion available.
	switch {
	case len(user) < 4:
		t.Skipf("USER=%q is too short to check for safely; run locally to exercise this", user)
	case user == "root" || user == "runner" || user == "build" || user == "jenkins" || user == "ubuntu":
		t.Skipf("USER=%q is a build identity, not a contributor alias", user)
	}

	var paths []string
	for _, pat := range []string{
		"*.go", "../client/*.go",
		"../../docs/*.md", "../../docs/*/*.md",
		"../../templates/*.tmpl",
		"../../examples/*.tf", "../../examples/*/*.tf", "../../examples/*/*/*.tf",
		"../../examples/*/*.md", "../../examples/*/*.sh",
		// JSON is included because captured-from-live fixtures are exactly where a username (or a
		// credential) arrives without anyone typing it: testdata/preflight was captured with
		// updatedBy fields and a real webhook shared secret intact, and no gate looked at it.
		"testdata/*/*.json", "../../examples/*/*/*.json",
		"../../README.md", "../../CHANGELOG.md", "../../CONTRIBUTING.md",
		"../../SUPPORT.md", "../../SECURITY.md", "../../scripts/*.sh",
	} {
		found, err := filepath.Glob(pat)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, found...)
	}
	if len(paths) == 0 {
		t.Fatal("globbed no files; the paths are wrong and this test is passing vacuously")
	}

	needle := strings.ToLower(user)
	var offenders []string
	for _, f := range paths {
		if f == "rename_complete_test.go" {
			continue // this file names $USER only via the environment, never literally
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(strings.ToLower(line), needle) {
				offenders = append(offenders, f+":"+itoa(i+1)+": "+truncate(strings.TrimSpace(line), 100))
			}
		}
	}
	if len(offenders) > 0 {
		t.Errorf("%d line(s) contain the current user's username (%q). Personal identifiers must not "+
			"ship in a published provider — rename to a neutral `example*` form. If a hit is a false "+
			"positive (a real word that happens to contain your alias), narrow the check rather than "+
			"deleting it:\n  %s", len(offenders), user, strings.Join(offenders, "\n  "))
	}
}
