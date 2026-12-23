# terraform-provider-acxd

Manage **agentic CX designer** (ACXD) conversational applications in **Amazon Connect Customer** as code.

An ACXD application is normally built by clicking through a console: draw the conversation flows, wire up
the webhooks that fetch customer data, attach a knowledge base, then build and deploy it. This
provider puts all of that in Terraform, so an application becomes a reviewable artifact you can diff,
promote between environments, and recreate from nothing.

> **Status: provided as-is.** Neither the Terraform AWS provider nor the AWS Cloud Control (`awscc`)
> provider covers ACXD; this provider does. It is maintained by AWS Professional Services, not by the
> ACXD service team, and it is not covered by AWS Support: you run and own it like any other
> open-source dependency. Report problems through
> [GitHub issues](https://github.com/amazon-connect/terraform-provider-acxd/issues).

```terraform
resource "acxd_application" "assistant" {
  name     = "insurance-assistant"
  settings = { language_codes = ["en-US"] }
}

resource "acxd_flow" "main_menu" {
  flow_id    = "mainMenu" # alphabetic only; a digit anywhere is rejected
  nodes_json = file("flows/main_menu.json")
}

resource "acxd_application_build" "v1" {
  application_id = acxd_application.assistant.id
  version        = "v1.0.0"

  # Cut a new build whenever the application's content changes. Hash the flows too,
  # not just settings — otherwise editing a flow cuts no build and the
  # deployment keeps serving the old one.
  content_hash = sha256(jsonencode({
    settings = acxd_application.assistant.settings
    flows    = [acxd_flow.main_menu.nodes_json]
  }))
}

resource "acxd_application_deployment" "production" {
  application_id = acxd_application.assistant.id
  build_id       = acxd_application_build.v1.build_id
  environment    = "production"
  language_codes = ["en-US"]
}
```

**23 resource types and 23 data sources**, every one scopable to a workspace. A complete 41-resource
insurance application — ten flows, the data requests that call its webhooks, slot types, context variables,
and a knowledge base with its articles — deploys in **one `terraform apply`**.

## What you get

| | |
|---|---|
| **The whole application in one place** | Flows, data requests, slot types, knowledge bases, guardrails, modalities, secrets, roles and users — plus the build and deploy steps that push it live. Not a subset that leaves you finishing in the console |
| **Adopt what already exists** | Every resource type is importable, so an application built in the console can be brought under Terraform without rebuilding it |
| **Promotion between environments** | Flow definitions are JSON, so `file("flows/main_menu.json")` moves a tested configuration from dev to prod unchanged. `data.acxd_application_build_diff` tells you what a candidate build changes before you promote it. [`examples/environments/`](examples/environments/) is the worked pattern — one config, four environments, selected by a variable rather than by provider aliases |
| **Several workspaces from one config** | Every resource takes its own `workspace_id`, so no provider aliases — including a workspace `acxd_workspace` creates in the *same* apply |
| **No flags or workarounds** | Plain `terraform apply` at default parallelism. The provider handles the service's create-rate limit, polls builds and deployments to a terminal state, and treats JSON attributes as semantically equal so formatting never shows as drift |

## Quick start

You need an ACXD **API token** (`acxd_live_…`) and Go 1.21 or newer. Getting the token is a one-time
console step: [SUPPORT.md](SUPPORT.md#getting-an-acxd-api-token). No AWS credentials are involved.

```sh
# 1. Install the latest release. install.sh builds the tagged source after verifying it against the
#    Go checksum database; the project publishes no prebuilt binaries.
git clone https://github.com/amazon-connect/terraform-provider-acxd.git
./terraform-provider-acxd/scripts/install.sh

# 2. Configure a new workspace with one application in it.
mkdir acxd-quickstart && cd acxd-quickstart
cat > main.tf <<'EOF'
terraform {
  required_providers {
    acxd = { source = "amazon-connect/acxd", version = "1.7.1" }
  }
}

provider "acxd" {
  region = "ca-central-1" # the region of the Amazon Connect instance your token belongs to
}

resource "acxd_workspace" "quickstart" {
  name = "terraform-quickstart"
}

resource "acxd_application" "hello" {
  workspace_id = acxd_workspace.quickstart.id
  name         = "hello-terraform"
  settings     = { language_codes = ["en-US"] }
}
EOF

# 3. Apply, look at it in the console, then clean up.
export ACXD_SDK_API_TOKEN=acxd_live_…   # keep the token out of the configuration
terraform init
terraform apply     # Plan: 2 to add
terraform destroy
```

Next:

- **Build a real application** from the worked examples: [`examples/`](examples/) (a small application),
  [`examples/full/`](examples/full/) (a complete 41-resource insurance application) and
  [`examples/environments/`](examples/environments/) (one application across dev, qa, staging and prod).
- **Look up any resource or data source** in [`docs/`](docs/): each page has a description, an
  example, every attribute and, where it applies, the import id.
- **Use an existing workspace** instead of creating one: set `workspace_id` on the provider or on each
  resource. `data.acxd_workspaces` lists the workspaces your token can reach.

Installing a specific version, lock files for a mixed-OS team and a shared mirror for CI are covered
in [SUPPORT.md](SUPPORT.md#installing). The provider installs under its registry address,
`registry.terraform.io/amazon-connect/acxd`, so configurations keep working unchanged if it is later
installed from the Terraform Registry. CI can `terraform plan` a new configuration with a placeholder
token, because a plan that only creates reads nothing.

### Building from source (contributors)

To run an unreleased build, compile it and point Terraform at the binary with a dev override — no
install step:

```sh
go build -o terraform-provider-acxd .
cat > /tmp/acxdrc <<EOF
provider_installation {
  dev_overrides { "amazon-connect/acxd" = "$(pwd)" }
  direct {}
}
EOF
cd examples
TF_CLI_CONFIG_FILE=/tmp/acxdrc ACXD_REGION=<your-region> ACXD_SDK_API_TOKEN=dummy \
  terraform plan   # → Plan: 8 to add
```

See [CONTRIBUTING.md](CONTRIBUTING.md) for the full development loop.

## Authentication

One credential: an ACXD **API token** (`acxd_live_…`), passed as `x-api-key`.

```hcl
provider "acxd" {
  region = "ca-central-1" # the region your Connect instance is in

  # api_token    — from env ACXD_SDK_API_TOKEN (keep it out of the configuration)
  # workspace_id — from env ACXD_WORKSPACE_ID; optional if every resource sets its own
}
```

Three things to know, in order of how likely they are to bite:

- **The token does not expire**, so CI can hold it as a stored secret and run unattended. It can only
  be *issued* from a console session — there is no API to mint one — so provisioning a pipeline is a
  manual step, done once.
- **The region must match the token.** A token belongs to one Amazon Connect instance in one region;
  presenting it elsewhere returns a `401`. So does a bad token, and so does a `workspace_id` the token
  cannot reach, so a `401` alone does not say which. When `workspace_id` is set on the provider, the
  provider checks the token once at configure time and, on a `401`, warns with all three causes and
  how to tell them apart.
- **A token is authorized at the *team* level, not per workspace** — so it can write to every
  workspace on the instance, and `workspace_id` selects a working context rather than a boundary. Pin
  the value rather than retyping it. See [SECURITY.md](SECURITY.md).

The browser JWT from a console session is **not** the token; pasting it gets a `401`.

## Using the resources

Each resource and data source is documented in [`docs/`](docs/). The behaviors most likely to catch
you out:

- **`acxd_flow`**: `nodes_json` is ForceNew, because a `PATCH` corrupts the build tree.
- **`acxd_application_build`**: keyed on `content_hash`. Hash everything the flows reference, not just
  the flows, or a change cuts no new build. It runs a reference pre-flight before building.
- **`acxd_application_deployment`**: changing `build_id` updates in place and keeps the Connect alias
  serving. Changing `application_id` or `environment` replaces the deployment, and the alias can be
  left pointing at nothing.
- **`acxd_slot_type`**: pin `value_id`, or a recreate assigns new ids and flow conditions that route on
  them stop matching.
- **`acxd_data_request`**: use the typed `webhook` block for `external`, `inline-static` and
  `flow-module` webhooks, and `webhook_json` for MCP and `provider` webhooks. Importing a flow-module
  data request still fills `webhook_json`.
- **Secrets**: the provider never reads a secret's value or a webhook header's value back into state,
  although the service now returns both to any caller allowed to read them. On Terraform 1.11 or later,
  use `value_wo` to keep them out of state too, and reference header secrets as `{<name>:NLX.Secret}`.
  See [SECURITY.md](SECURITY.md).
- **`acxd_role`**: use the permission ids the role API returns, such as `ds:CreateFlow`,
  `ds:CreateApplication` and `ds:CreateDataRequest`. Older ids (`ds:CreateTree`, `ds:CreateBot`,
  `ds:CreateVariable`) are read back under the new names, and the apply fails.
- **`acxd_knowledge_base_publication`**: publishing is what makes a knowledge base's articles
  searchable. Change `content_hash` to republish.
- **`data.acxd_workspaces`** lists every workspace your token can reach, including other teams' on the
  same Amazon Connect instance. Filter it by name before acting on it.

### Adopting an application built in the console

Every resource type can be imported, so an existing application can come under Terraform without being
rebuilt. Write the resource blocks, add an `import` block for each (the import id is on each resource's
page in `docs/`), and run `terraform plan` until it shows only imports and no changes. A secret imports
without its value, because the provider does not read it back, so set `value_wo` (or `value`) in the
configuration. On an imported `acxd_flow`, declare `ai_description` and `language_codes` before its
first `nodes_json` or `slot_types` edit: a replacement re-creates the flow from configuration alone,
and a plan that would drop either fails and prints the lines to add.

### Creating a workspace, and populating it in one apply

`acxd_workspace` needs only an API token and a region. Set `workspace_id` on the **resources**, as in
the quick start, not on the provider block: Terraform does not allow provider configuration to depend
on a resource's computed attribute. A `destroy` then removes the workspace last.

### Long-running operations

`acxd_application_build`, `acxd_application_deployment`, `acxd_knowledge_base_publication` and
`acxd_live_sync_script_build` poll the service until it reaches a terminal state, and each accepts a
`timeouts` block. The default `create` timeout is 5 minutes, or 10 for a knowledge base publication.
Raise it for a large application, because a build takes longer as the flow count grows:

```terraform
resource "acxd_application_build" "v" {
  # …
  timeouts = { create = "20m" }
}
```

`acxd_knowledge_base` waits for its asynchronous delete, and takes a `delete` timeout (default 3
minutes).

## Before you run this in production

Two service behaviors to plan around. Neither is something a configuration change fixes.

**A successful build and deploy does not mean the application is valid.** `BUILT` means the service
assembled the application, not that it can serve. Five known mistakes build cleanly and are then rejected by
the console's **Publish** action:

1. a `{Context.*}` reference to a context variable that does not exist;
2. a data-request field a flow reads but the request's response schema does not declare;
3. a knowledge base referenced by name where an id is required;
4. a `user_choice` node eliciting a slot type the flow does not declare;
5. a `{System.capturedIntent}` redirect on an untrained flow.

The SDK has no operation that validates an application, so the provider checks all five itself:

- `acxd_flow` validates its own node graph at **plan time**: mistakes 4 and 5, plus dangling edges and
  a missing or duplicated `start` node. No credentials, no API call.
- `acxd_application_build` runs a **cross-resource pre-flight** against the workspace before cutting a
  build: mistakes 1 to 3, plus data requests that do not exist and redirects to flows the application
  does not include. It refuses to build if one fails. `skip_preflight = true` bypasses it; a workspace
  it cannot read warns rather than blocks.

**This is not a substitute for Publish.** Anything the console checks beyond these five is still
invisible here, so run Publish after the first apply of a new application. The SDK's own pre-promotion check,
`data.acxd_application_build_diff`, shows what a build changes, not whether it is valid.

**A `deployed` build is not necessarily the build serving customers.** Connect routes traffic by an
**alias**, which is not exposed through the SDK, so the provider can neither read nor manage the
binding that decides which build a caller reaches — and `terraform plan` cannot show drift on it.
After promoting to production, confirm in the console which build is serving before calling the
promotion done. The same applies on the way out: `destroy`,
or changing `application_id`/`environment`, deletes the record while the alias keeps routing to a
build nothing tracks. Changing `build_id` is the safe path — it PATCHes in place for this reason.

If you delete resources **by hand**, order matters: application → flows → data requests → slot types
→ knowledge bases. The service rejects deleting a record that is still referenced. Duplicates sharing a name
must be deleted **by id** — document names are not unique, so a delete by name is ambiguous.

## What is tested

Unit tests run on every pull request and every push to `main`. The acceptance suite runs against a live ACXD workspace: it creates,
updates, imports and destroys real `zzprobe*` resources across every resource type, and it edits
resources outside Terraform to prove the next `plan` reports the change. It skips unless `TF_ACC=1`;
see [CONTRIBUTING.md](CONTRIBUTING.md#acceptance-tests-create-and-delete-real-resources) to run it.

Known gaps:

- **Pagination past the first page has no acceptance test.** The client follows `nextToken` and
  errors on a repeated token rather than truncating, and it has been seen to page past the first
  page by hand against a large account, but no test in the acceptance suite depends on it.
- **Retry and backoff are unit-tested, not observed against real throttling.** 429 and 5xx responses
  are retried, honoring `Retry-After`; POSTs deliberately are not, except the flow and slot-type
  creates below.
- **Create serialization is per process.** Two people applying to one workspace at the same time can
  still collide; the provider retries a flow or slot-type create on a `429`, on a `409` saying the
  item was modified concurrently, and on the `exceeded the limit of ... items` `500`, and a flow
  create also on any `409` after which a read finds its `flow_id` free.

## Layout

```
main.go                             plugin entrypoint (providerserver.Serve); `version` via -ldflags at release
internal/client/client.go           SDK HTTP client, retry/backoff, write-time normalizers
internal/provider/provider.go       provider schema + config; registers 23 resources + 23 data sources
internal/provider/resource_*.go     one file per resource type
internal/provider/datasource_*.go   the 21 read-only data sources (shared lookup in datasource_lookup.go)
internal/provider/refresh_helpers.go  shared refresh/hydration helpers and the tri-state `existence` type
internal/provider/typed_helpers.go  plan-time validators, the auth-vs-missing-route classifier, and
                                    `listFindErr` — the LIST-and-filter read path for domains with no GET-by-id
internal/provider/create_rate_limit.go  the shared create mutex + narrow retry
internal/provider/planmodifiers.go  ForceNew helper for list attrs; jsonSemanticEquality
docs/                               registry-shaped docs: 23 resource pages + 23 data-source pages
SUPPORT.md                          for USERS: installing, token handling, config reference, troubleshooting
SECURITY.md                         reporting a vulnerability; credentials, what lands in state, threat surface
CONTRIBUTING.md                     for CHANGES: build, tests, and the four non-negotiable rules
.github/workflows/ci.yml            CI: build/test, gofmt, golangci-lint, docs, schema, govulncheck, gitleaks
.github/workflows/codeql.yml        CodeQL code scanning for the Go source and the workflows
.github/dependabot.yml              Dependabot updates for Go modules and pinned GitHub Actions
.gitleaks.toml                      secret-scanning rules, including the acxd_live_ token format
examples/main.tf                    minimal example (Plan: 8 to add)
examples/full/main.tf               complete example application (Plan: 41 to add)
examples/environments/              one application across dev/qa/staging/prod from one config (Plan: 7 to add)
scripts/install.sh                  builds a release from verified source into Terraform's implied local mirror
```
