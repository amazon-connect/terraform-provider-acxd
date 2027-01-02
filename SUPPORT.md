# Support

This page is for people **using** the provider. If you are changing it, read
[CONTRIBUTING.md](CONTRIBUTING.md) instead.

## Status and compatibility

Neither the Terraform AWS provider nor the AWS Cloud Control (`awscc`) provider covers Amazon Connect
ACXD; this provider does. It is **provided as-is**: AWS Professional Services
maintains it, not the ACXD service team, and it is not covered by AWS Support. Report problems through
[GitHub issues](https://github.com/amazon-connect/terraform-provider-acxd/issues).

Releases follow [semantic versioning](https://semver.org/). **Attribute names and types are the public
interface**: renaming or retyping one breaks existing state, so it only happens in a major version.
That promise is why the deprecated `settings_json` / `fields_json` attributes still work alongside
their typed replacements. `webhook_json` is not deprecated: it is how you configure MCP and `provider`
webhooks, which the typed `webhook` block does not model (flow-module webhooks have a typed
`flow_module` block).

## Getting an ACXD API token

You need one before any resource will read or write. Creating the first one is a **manual, one-time
step** — there is no API to mint the first key. In agentic CX designer:

1. Go to **Admin Hub → Programmatic Users** (account administrator access required).
2. **Create Programmatic User**, give it a name, and assign a role.
3. Select the user and **Generate API Key**. Copy it immediately — the key (`acxd_live_…`) is shown
   only once. A user can have up to two keys.
4. Export it, and do not put it in a `.tf` file:

   ```sh
   export ACXD_SDK_API_TOKEN="acxd_live_…"
   export ACXD_REGION="us-east-1"      # the region of your Amazon Connect instance
   ```

Three things that save time:

- **The browser session token is not the API key.** Copying a bearer token out of your browser's
  developer tools gets you a `401`. You want the `acxd_live_…` value.
- **The key does not expire**, so this step is once per person, not once per session. It also means a
  leak has to be rotated rather than waited out.
- **One key per person, never a shared one.** A key cannot be scoped narrower than the team, so a
  shared key is a shared blast radius with no attribution.

## If several of you are working at once

**Give each person their own workspace.** It costs one resource and prevents the most likely way to
do real damage:

```terraform
resource "acxd_workspace" "mine" {
  name = "sandbox-<your-name>"
}

resource "acxd_application" "assistant" {
  workspace_id = acxd_workspace.mine.id   # every resource takes its own
  name         = "assistant"
  settings     = { language_codes = ["en-US"] }
}
```

**A key is authorized at the *team* level, not per workspace.** Yours can write to every workspace on
the Amazon Connect instance, so `workspace_id` selects a working context rather than a boundary — and
a typo in it is a successful apply into a colleague's application, not an error. Creating a workspace needs
nothing but a key and a region.

Two more things worth agreeing before the second person starts:

- **Use a remote state backend with encryption from the first apply**, not local state. State holds
  secret values in cleartext (see [SECURITY.md](SECURITY.md)).
- **Do not run the acceptance suite casually.** `make testacc` creates and destroys real resources in
  the workspace you point it at, and refuses to run against an unrecognized target unless you set
  `ACXD_ALLOW_PROD_MUTATION=1`. Do not export that in a shell you also use for real applies.

## Installing

```sh
git clone https://github.com/amazon-connect/terraform-provider-acxd.git
cd terraform-provider-acxd
./scripts/install.sh            # newest release; or pin one: ./scripts/install.sh v1.9.2
```

The project does not publish prebuilt binaries. The script fetches the release's tagged source
through the Go module proxy, verifies it against the public Go checksum database (`sum.golang.org`),
verifies every dependency against the release's `go.sum`, and builds it locally. A source or
dependency that does not verify stops the install. It runs on macOS and Linux (and Windows under Git
Bash or WSL) and needs **Go 1.21 or newer**. The build always uses the exact Go toolchain the release
declares, which Go downloads and verifies if you do not have it, so the build is reproducible: two
people installing the same version get byte-identical binaries.

Then in your configuration:

```terraform
terraform {
  required_providers {
    acxd = {
      source  = "amazon-connect/acxd"
      version = "~> 1.0"
    }
  }
}
```

**No `provider_installation` block is needed.** The script installs into
`~/.terraform.d/plugins/registry.terraform.io/amazon-connect/acxd/<version>/<os>_<arch>/`, which
Terraform searches as an *implied local mirror*, so `terraform init` resolves it normally and writes a
lock file.

`terraform init` will say `Installed amazon-connect/acxd v1.9.2 (unauthenticated)` and warn about
`Incomplete lock file information`. **Both are expected.** Terraform verifies signatures only for
providers installed from a registry; from a local mirror it computes the hash itself, which is why
`install.sh` verifies the source before building it.

### Lock files on a mixed-OS team

A lock file written on one machine records the hash for **that platform only**, so committing it will
break `terraform init` for anyone on a different OS or architecture. Because the build is
reproducible, every teammate's build produces the same hashes. To record all of them:

```sh
ALL_PLATFORMS=1 ./scripts/install.sh          # populate the mirror for every target
terraform providers lock -fs-mirror="$HOME/.terraform.d/plugins" \
  -platform=darwin_amd64 -platform=darwin_arm64 \
  -platform=linux_amd64  -platform=linux_arm64 -platform=windows_amd64
```

`-fs-mirror` is required: without it, `terraform providers lock` looks for the provider in the
Terraform Registry. And it can only hash platforms it can find, which is why the mirror has to be
populated first.

### A shared mirror for a team or CI

To install once for everyone, point `PLUGIN_DIR` at a shared path and give Terraform an explicit
mirror:

```sh
PLUGIN_DIR=/opt/terraform/plugins ALL_PLATFORMS=1 ./scripts/install.sh
```

```hcl
# ~/.terraformrc, or the file named by TF_CLI_CONFIG_FILE
provider_installation {
  filesystem_mirror {
    path    = "/opt/terraform/plugins"
    include = ["registry.terraform.io/amazon-connect/acxd"]
  }
  direct {
    exclude = ["registry.terraform.io/amazon-connect/acxd"]
  }
}
```

## Before you file a bug

Several behaviors below come from the service rather than the provider, and each is handled
deliberately — please do not "fix" them by removing the handling (see CONTRIBUTING.md, rule 3).

**Three different mistakes all return the same `401 Unauthorized`:**

1. **The `workspace_id` is not one your key can reach** — key fine, workspace not yours.
2. **The `region` does not match the key** — a key is regional, and presenting a valid one to another
   region's endpoint returns this same 401.
3. **The key really is bad** — wrong kind, or revoked.

**To tell them apart, send a request with no `x-workspace-id` header at all.** A
`400 Missing required header: x-workspace-id` proves the key *and* region are fine and the workspace
is the problem; a `401` means the key or the region is wrong:

```sh
curl -s -o /dev/null -w '%{http_code}\n' -H "x-api-key: $ACXD_SDK_API_TOKEN" \
  "https://api.acxd.connect.$ACXD_REGION.amazonaws.com/sdk/team"
# 400 -> key and region good, workspace_id is wrong
# 401 -> key or region is wrong
```

Because **a key does not expire**, a 401 almost never means a stale key — check the workspace id and
the region first. When `workspace_id` is set on the provider, the provider runs this check itself at
configure time and, on a `401`, warns with all three possible causes.

**Workspace ids are discoverable.** `data.acxd_workspaces` lists the workspaces your key can reach, and
`acxd_workspace` can create one, with nothing but a key and a region.

**One key means one team, which means one Amazon Connect instance.** Nothing in a request names an
instance; the key *is* the binding.

**Some writes are serialized inside the provider, on purpose.** The service refuses or loses some
writes that overlap, and the provider serializes and retries those internally. So do **not** pass
`terraform apply -parallelism=1` — that would serialize your whole apply, including everything with
no such limit.

**Three collections have no GET-by-id operation**: analytics tags, context variables, and knowledge
base documents. Reads and data sources resolve them by listing and filtering, which is slower and is
why those data sources look up by name.

**Webhook header values cannot be imported.** The service does not return them on read, so
`terraform import` recovers header names but not values. Re-supply them in configuration after an
import.

**Builds, deployments and knowledge bases are asynchronous.** The provider polls them to completion,
and a knowledge base delete can take a short while to settle.

**`acxd_workspace` needs no other workspace.** Its own `workspace_id` attribute is deprecated and
ignored. To create a workspace and populate it in one apply, set `workspace_id` on the **resources**,
never on the provider block — Terraform forbids provider configuration that depends on a managed
resource.

## Configuration reference

Every attribute is optional in the schema, because each can come from the environment instead. In
practice you need a key and either a `region` or an `endpoint`.

| Attribute | Environment variable | Notes |
|---|---|---|
| `api_token` | `ACXD_SDK_API_TOKEN` | Prefer the environment variable |
| `region` | `ACXD_REGION` | Validated for shape only, never against an allowlist |
| `workspace_id` | `ACXD_WORKSPACE_ID` | Optional on the provider; every resource takes its own |
| `endpoint` | `ACXD_SDK_URL` | Overrides `region`, for an endpoint the regional rule does not cover |

An empty string is treated as *supplied* and does **not** fall back to the environment. Use `null`
for that.

## Handling the API key

**Do not put a key in a `.tf` file.** Use `ACXD_SDK_API_TOKEN`. `.tf` files get committed, and a key
is shown once at creation and cannot be re-read — so a leaked one has to be rotated, not recovered.

If you believe a key has leaked, rotate it first and report second.

## Reporting a problem

- **A security issue:** follow [SECURITY.md](SECURITY.md). Do not open a public issue.
- **A bug or a feature request in the provider:** open a
  [GitHub issue](https://github.com/amazon-connect/terraform-provider-acxd/issues). Include the
  provider version, the `region`, the resource type and the full Terraform error. Run with
  `TF_LOG=debug` if the failure is in an API call — the client logs the method and path, and never the
  key.
- **A problem with the ACXD service itself**, independent of Terraform: contact AWS Support.
