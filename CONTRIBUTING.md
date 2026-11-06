# Contributing

Thanks for helping out. This provider manages live conversational agents, so a
couple of the rules below are stricter than the usual Go project's — please read
[Rules that are not negotiable](#rules-that-are-not-negotiable) before your first
change.

## Requirements

- Go 1.26.10 or later. This is a **security floor, not a convenience**: `govulncheck` covers the
  standard library, and earlier releases carry known `crypto/x509` and `net/http` vulnerabilities this
  provider's code reaches. Go 1.25 is out of security support, so no 1.25 patch release fixes them.
  Building with an older release fails the `govulncheck` CI job
- Terraform 1.0 or later (1.5+ recommended)
- A GNU-compatible `make` (the file is `GNUmakefile` on purpose, so BSD make on
 macOS does not silently pick up the wrong syntax)

## Build

```sh
make build # -> ./terraform-provider-acxd
make vet
make fmt # gofmt -s -w .
```

Everything must stay green:

```sh
go build ./... && go vet ./... && go test ./...
```

## What CI enforces

[`.github/workflows/ci.yml`](.github/workflows/ci.yml) runs seven jobs. A failure in
any one of them turns the run red, so each has a local mirror worth running before
you push:

| CI job | What it checks | Run it locally |
| --- | --- | --- |
| `build / vet / test` | `go mod download`, `go mod verify`, `go build -mod=readonly ./...`, `go vet ./...`, `go test -mod=readonly ./... -timeout=120s` — on Go 1.25.8 **and** `stable`. `-mod=readonly` is what turns accidental dependency drift into a failure instead of a silent resolve. | `go build ./... && make vet test` |
| `gofmt` | `gofmt -l -s .` is empty. | `make fmtcheck` |
| `govulncheck` | Dependency **and stdlib** CVEs, call-graph aware, pinned to v1.1.4. (`gosec` runs inside `golangci-lint`.) See [SECURITY.md](SECURITY.md) | `go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...` |
| `secret scanning (gitleaks)` | gitleaks 8.30.1 over the full history with [`.gitleaks.toml`](.gitleaks.toml), which adds a rule for the `acxd_live_` key format to the default ruleset. `TestSecretRulesetHasNoFalsePositives` runs the same rule over every tracked file in the unit suite | `gitleaks git --config .gitleaks.toml --redact .` |
| `golangci-lint` | golangci-lint pinned to **v2.12.2**, enabled set in [`.golangci.yml`](.golangci.yml): the `standard` group plus `revive`, `misspell`, `bodyclose`, `errorlint`, `nolintlint`, `unconvert`. These report defects `go vet` does not: a response body left unclosed, a wrap that uses `%v` instead of `%w` and so breaks the `errors.Is`/`errors.As` retry classification in `internal/client`, a `nolint` with no explanation. Any finding fails the job. | `make lint` (needs golangci-lint on `PATH`) |
| `docs / examples fmt` | `make tffmtcheck` (`terraform fmt -check -recursive examples/`, because examples ship verbatim into `docs/`) then `make docscheck` (re-renders the docs into a scratch directory and diffs that against `docs/` as it stands in your working tree — deliberately not against git, so a legitimately regenerated-but-uncommitted `docs/` is not a false alarm). | `make tffmtcheck docscheck` |
| `terraform provider schema` | Builds the plugin, loads it over the go-plugin handshake through `dev_overrides`, runs `terraform validate` and `terraform providers schema -json`, and asserts `acxd_flow` is present. Catches what a Go build cannot: a malformed attribute, a Required+Computed conflict, a resource that fails to register. | the snippet below |

The lint job is not advisory, and the exact version pin is why it can afford not to be:
every golangci-lint release adds checks, so on `latest` a PR that changed nothing could
fail — exactly the flakiness that got lint declared "optional" here once before. The
`revive` rules in `.golangci.yml` are enumerated for the same reason. Bumping either the
pin or the rule list is a deliberate commit that owns its new findings.

Reproducing the schema job locally:

```sh
make build
cat > /tmp/acxdrc <<EOF
provider_installation {
 dev_overrides { "amazon-connect/acxd" = "$(pwd)" }
 direct {}
}
EOF
cd examples
TF_CLI_CONFIG_FILE=/tmp/acxdrc terraform validate
TF_CLI_CONFIG_FILE=/tmp/acxdrc terraform providers schema -json | head -c 400
```

`validate` and `providers schema` never call the provider's `Configure`, so they
need no credentials.

## Running against a local build

`make install` places the binary in `~/.terraform.d/plugins/...` so a plain
`terraform init` finds it. For day-to-day work the `dev_overrides` block above is
usually easier — it skips `init` entirely.

## Tests

### Unit tests (no credentials, safe anywhere)

```sh
make test
```

These cover the API-independent logic that carries the real value: JSON Schema
keyword stripping, flow-node normalization and UUID remapping, endpoint
resolution, JSON merging, full schema validation through the framework, and the
`Sensitive`-attribute regression guard.

### Acceptance tests (create and delete real resources)

```sh
export TF_ACC=1
export ACXD_SDK_API_TOKEN=… # see the auth caveat below
export ACXD_WORKSPACE_ID=… # the workspace the fixtures are created in
export ACXD_REGION=ca-central-1 # the region of the Connect instance the token belongs to
make testacc
```

> **Acceptance tests mutate a real ACXD workspace.** They create, modify, and
> delete resources in the workspace named by `ACXD_WORKSPACE_ID`. Never point them
> at a workspace serving traffic. Use a scratch workspace.

**The suite refuses to run against a target it cannot prove is non-production**, and it will refuse the
command above. That is deliberate rather than an obstacle: `region` resolves to
`api.acxd.connect.<region>.amazonaws.com`, which **is** the GA gateway, so there is no such thing as a
non-production region endpoint. Two ways forward:

```sh
# Declare which gateways are non-production (ids, not URLs — a stage path must not defeat the match):
export ACXD_NONPROD_GATEWAY_IDS=abc123xyz
export ACXD_SDK_URL=https://abc123xyz.execute-api.us-west-2.amazonaws.com/somestage

# Or accept the risk explicitly, per run. Every use is announced in the test log:
export ACXD_ALLOW_PROD_MUTATION=1
```

Fixtures are all `zzprobe`-prefixed and the sweeper deletes **only** names matching `^zzprobe`, so a
mis-typed filter cannot reach a colleague's work. Check for leftovers after a killed run — a terminated
test process skips its own destroy step, which is the one way this suite leaks.

```sh
make testacc # everything
go test ./internal/provider/ -run TestAccRole -v -count=1 # one test, no cache
```

Acceptance tests **must** self-skip when `TF_ACC` is unset — call `skipUnlessAcc(t)`
as the first line of any new one, and `testAccPreCheck(t)` after it. This is what
keeps `go test ./...` runnable by anyone, in any environment, and it is enforced by
convention rather than tooling, so please don't break it.

Note that `api_token` currently has to be issued from an interactive browser
session. There is no machine-to-machine credential path yet, which is why
acceptance tests do not run in CI.

**The token itself does not expire.** A `401` is therefore almost never staleness —
it is nearly always a wrong `workspace_id` or `region`. See
[SUPPORT.md](SUPPORT.md) for the one-line probe that separates the three cases.

## Documentation

`docs/` is **entirely generator output. Never hand-edit a file under it.** `make
docscheck` re-renders the docs into a scratch directory and diffs that against `docs/` as it
stands in your working tree, and the `docs / examples fmt` CI job runs it — so a hand edit does
not survive, it just fails the build.

The hand-written surface is three places, none of them `docs/`:

- [`templates/index.md.tmpl`](templates/index.md.tmpl) — the provider landing page.
 It pulls the generated provider schema table in via `{{ .SchemaMarkdown }}`, which is
 why regenerating no longer loses that prose (it did once, before the template existed).
- The `MarkdownDescription` on each schema attribute in `internal/provider/`. This is
 where per-attribute documentation actually lives; the tables in `docs/resources/` are
 rendered from it. A wrong description is worse than a missing one, so treat it as part
 of the change that alters the attribute.
- `examples/resources/<type>/` and `examples/data-sources/<type>/` — rendered **verbatim** into
 that type's Registry page, which is why the `terraform fmt` gate covers `examples/`. The other
 directories (`full`, `lifecycle`, `apply`) are not rendered anywhere; they are
 fixtures, and the gate covers them only because it is simpler to format the whole tree.

So a schema change is: edit the `MarkdownDescription` (and the example, if the attribute
needs one), run `make docs`, and commit the regenerated `docs/` in the same change.

`tfplugindocs` is fetched on demand rather than vendored, because it is not a build
dependency. It is pinned (`TFPLUGINDOCS_VERSION` in [`GNUmakefile`](GNUmakefile)) rather
than tracking `@latest`, because `make docscheck` fails on any diff: an unrelated
generator release that changes one line of rendering would otherwise fail a PR that
changed nothing. Bumping the pin is a deliberate commit that owns the re-render.

## Rules that are not negotiable

### 1. Attribute renames and retypes break existing state

Terraform state stores attribute values by name. Renaming an attribute, or
changing its type, makes existing state unreadable — a practitioner's next `plan`
can show a destroy-and-recreate of a **live, deployed agent**.

- **Adding** an optional attribute is fine.
- **Renaming** or **retyping** one is a breaking change: it requires a major
 version bump, and ideally a state-upgrade implementation
 (`resource.ResourceWithUpgradeState`).
- Do not "fix" an attribute name for tidiness. The name is the interface.

This applies to computed attributes too, and to nested attribute names inside
`slot_types`, `values`, and friends.

#### Removing a deprecated attribute at v1.0 needs no `Version:` bump

Three attributes are deprecated and slated for removal at v1.0 — `settings_json` on
`acxd_application`, `webhook_json` on `acxd_data_request`, `fields_json` on
`acxd_context_variable` — and the `acxd_context_attribute` resource type goes with them.
The instinct when deleting them is to bump the resource's schema `Version:` and add an
`UpgradeState`. Do neither.

When the state version Terraform sends equals the schema's current version, the framework
never reaches a provider-defined upgrader. `UpgradeResourceState` takes a passthrough
branch that unmarshals the prior raw state against the *current* schema with
`IgnoreUndefinedAttributes: true`, which as the framework's own comment puts it "will
silently skip over fields in the JSON that do not have a matching entry in the schema"
(`internal/fwserver/server_upgraderesourcestate.go` in terraform-plugin-framework
v1.15.0 — the pinned version — the `req.Version == req.ResourceSchema.GetVersion()`
branch). A deleted attribute is exactly such a field, so leaving `Version` at 0 drops it
from state on the next refresh with no migrator written.

Bumping `Version` without a matching `StateUpgrader` is not merely redundant, it is
actively harmful. The same function then falls through to the upgrader path, and for a
resource that does not implement `ResourceWithUpgradeState` it returns the hard error
"Unable to Upgrade Resource State ... implemented without an UpgradeState() method".
Everyone holding version-0 state — including the live agent config in
a live-agent import — would be unable to plan at all.

For the `acxd_context_attribute` removal, `UpgradeState` is structurally inapplicable
anyway: deleting a resource *type* leaves no schema for the framework to upgrade state
into. The migration path there is a state-only move,
`terraform state mv acxd_context_attribute.x acxd_context_variable.x`, which is what the
deprecation text in `internal/provider/resource_context_variable.go` already tells users.

`TestDataRequestWebhookMigrationIsAdditive` in
`internal/provider/data_request_webhook_test.go` asserts `Schema.Version` is still 0 — for
`acxd_data_request` only. `acxd_application` (`settings_json`) and `acxd_context_variable`
(`fields_json`) have no such assertion, so a `Version:` bump on either would go uncaught. Adding
the two is worth doing; until then this rule rests on review rather than on a test.

### 2. Dependencies are pinned and must stay in sync

```
github.com/hashicorp/terraform-plugin-framework v1.15.0
github.com/hashicorp/terraform-plugin-testing v1.13.0
github.com/hashicorp/terraform-plugin-go v0.27.0
```

These three are a **known-compatible set**. `terraform-plugin-testing` and
`terraform-plugin-framework` both depend on `terraform-plugin-go`'s protocol
types; bumping one alone produces either a compile error at the
`ProtoV6ProviderFactories` boundary or, worse, a runtime protocol mismatch that
only shows up under `terraform apply`.

- Never run `go get -u` or `go mod tidy` with upgrades.
- If you must touch dependencies, use `GOFLAGS=-mod=mod`, then re-pin all three
 together and confirm `go build ./... && go vet ./... && go test ./...` plus the
 schema check above.
- Upgrade the three as one change, with the version bumps in the commit message.

CI runs `go build -mod=readonly` and `go mod verify` so an accidental drift fails
rather than silently resolving.

### 3. Do not remove an encoded workaround without evidence

The comments in `internal/` that read like war stories are load-bearing. Each one
records a service behavior verified against a live workspace — the tri-state
`existence` type that refuses to infer deletion from a failed check, the
`jsonSemanticEquality` plan modifier, `NormalizeNodes`, the `isSensitive` strip,
adopt-by-name on 5xx, `Sensitive` on `webhook_json`/`fields_json`. Removing one
because it "looks unnecessary" reintroduces a defect that destroyed or duplicated
live resources once already.

If you believe a workaround is obsolete because the service was fixed, say so in
the PR with the date and the observed behavior, and leave the comment in place
noting when it stopped being needed.

### 4. Never commit state files

`terraform.tfstate` contains secrets in cleartext (data-request webhook headers
carry shared secrets). `.gitignore` covers the usual names; don't add exceptions.

## Submitting a change

1. Keep the change focused; one behavior per PR.
2. Reproduce the CI jobs locally: `make fmtcheck vet test lint tffmtcheck docscheck`, plus
 govulncheck, gitleaks and the schema check. Note `fmtcheck`, not `fmt`: `make fmt` REWRITES your files, so it can
 never fail and does not reproduce the gate. See [What CI enforces](#what-ci-enforces) —
 `make fmt vet test`
 alone leaves `golangci-lint`, `docscheck`/`tffmtcheck` and the schema check unrun, and
 none of those three is implied by a green `go test`.
3. Add or update a unit test. If the defect could only be caught by a real apply,
 add an acceptance-test step and say so in the PR.
4. For a schema change: update the attribute's `MarkdownDescription`, then run `make docs`
 and commit the regenerated `docs/`. Do not edit `docs/` by hand.
5. Add a `CHANGELOG.md` entry under `## [Unreleased]`, in the appropriate Keep-a-Changelog
 subsection: `### Added`, `### Changed`, `### Fixed`. If the change is a breaking one, say exactly
 what breaks.

## Releasing

A release is a **version tag** (`vX.Y.Z`) on `main`, plus a GitHub release whose notes are the
CHANGELOG entry. The project publishes **no prebuilt binaries**: users build a tag from source with
[`scripts/install.sh`](scripts/install.sh), which verifies the source against the Go checksum
database and builds with the exact toolchain the release's `go.mod` declares. So:

- **The `go` line in `go.mod` is part of the release.** It decides which Go toolchain every user
  builds with, so raising it is how a Go security fix reaches users. Treat a change to it like a
  dependency change.
- **Never move or delete a pushed tag.** The checksum database records each version's content the
  first time anyone fetches it, so a re-pointed tag fails verification for everyone. Fix forward with
  a new patch version.
- **A human confirms the CHANGELOG before tagging**, because this provider carries live-state
  compatibility guarantees.

[`terraform-registry-manifest.json`](terraform-registry-manifest.json) declares
`metadata.protocol_versions: ["6.0"]`. It is not used by source installs, but keep it: if the
provider is ever published to the Terraform Registry, it is required there, since without it the
Registry assumes protocol 5 and Terraform fails to load the plugin.

Prebuilt, signed binaries may be added later. That needs a separate release design that meets
Amazon's binary-signing requirements (signing isolated from the build, keys held in a managed key
store, platform signing for macOS and Windows) and its own security review, so do not add a binary
release workflow in an ordinary change.

## Code of Conduct

This project has adopted the [Amazon Open Source Code of Conduct](https://aws.github.io/code-of-conduct).
For more information see the [Code of Conduct FAQ](https://aws.github.io/code-of-conduct-faq) or contact
opensource-codeofconduct@amazon.com with any additional questions or comments.

## Security issue notifications

If you discover a potential security issue in this project, notify AWS/Amazon Security through the
[vulnerability reporting page](https://aws.amazon.com/security/vulnerability-reporting/), as described
in [SECURITY.md](SECURITY.md). Please do **not** create a public GitHub issue.

## Licensing

See the [LICENSE](LICENSE) file for our project's licensing. We will ask you to confirm the licensing
of your contribution.
