# One application, four environments, one configuration

```sh
cp dev.tfvars.example dev.tfvars

export ACXD_REGION=ca-central-1
export ACXD_SDK_API_TOKEN=acxd_live_…
export TF_VAR_webhook_secret="$(your-secret-store get acxd/dev/webhook)"

terraform init
terraform plan -var-file=dev.tfvars     # → Plan: 7 to add
```

`terraform plan` from empty state needs only `ACXD_REGION` and any non-empty token — a create-only
plan makes no API call. Verified: `Plan: 7 to add`, exit 0.

Promoting is the same command with a different var file:

```sh
terraform apply -var-file=prod.tfvars
```

## What makes this work

**Every resource takes its own `workspace_id`.** So an environment is a *variable*, not a provider
alias. That is unusual — most providers scope the target at the provider block, which forces one
aliased provider per environment and two configurations to keep in sync. Here `workspace_ids[var.environment]`
is the whole mechanism, and the workspace boundary is the blast radius: an apply for `development`
cannot touch production objects because it never sends production's workspace header.

**The flow graph lives in `flows/*.json` and is read with `file()`.** This is the part worth copying.
The bytes on disk are what move between environments, so "development and production run the same
flow" is a fact about the repository rather than a claim about two JSON blobs someone kept in sync by
hand. A diff of `flows/` is a complete diff of conversational behavior.

**Everything environment-specific is in `variables.tf`.** If something else needs to differ, add a
variable — don't fork the configuration. `prod.tfvars.example` differs from `dev.tfvars.example` by
two lines.

## Layout

| File | Why |
|---|---|
| `main.tf` | The application. Identical in every environment |
| `variables.tf` | Everything that differs, and nothing else |
| `flows/authenticate.json` | The promoted artifact. Byte-identical across environments. It is a stand-in: it asks for a customer id and verifies nothing. A real authentication flow verifies the caller, for example through a data request, before it reveals any account data |
| `dev.tfvars.example`, `prod.tfvars.example` | Copy to `.tfvars` and fill in. `*.tfvars` is gitignored here because those files routinely hold secrets |

## The one thing Terraform cannot verify

Connect routes traffic by an **alias**, and the SDK exposes no alias operations — so the provider can
neither read nor manage the binding that decides which build a caller actually reaches.

Because the alias is outside the SDK, a deployment record can report a build as `deployed` while the
alias still routes callers to an older one — and `terraform plan` cannot show drift on it.

So a green apply means *"the deployment record points at this build"*, **not** *"customers are hearing
this build"*. The `verify_alias_manually` output exists to say so at the end of every apply. Until
there is an alias API, confirm in the console before calling a production promotion done.

Two consequences worth designing around:

- **Promote by changing `build_id`.** It PATCHes the deployment in place, which preserves the alias
  binding. Changing `application_id` or `environment` is ForceNew — it deletes the record while the
  alias keeps routing, which is exactly how an environment ends up serving a build nothing tracks.
- **`terraform destroy` has the same blind spot.** It removes the deployment record; the alias is
  unaffected and keeps pointing at whatever it pointed at.

## Other things this example encodes

**Each environment needs its own encrypted state backend.** `webhook_secret` is in state in
**cleartext** — `sensitive` controls console redaction, not storage. `main.tf` carries a commented
`backend "s3"` block with a per-environment key; it is commented only so this directory runs with
local state for a read-only plan.

**The webhook/deployment environment asymmetry.** A deployment can be `development`, `qa`, `staging`
or `production` — four values. A data request's webhook `environments` map takes only `development`
and `production`. So a `qa` or `staging` deployment has no matching webhook environment, and this
example points both at the development backend via `local.webhook_env`. If you run a real qa backend,
that is the gap to design around. Set **both** webhook environments regardless: the Test-widget
Simulator calls `development`, and an empty development environment makes every call a silent no-op.

**`content_hash` covers the flow file.** Hashing only `settings` means editing a flow replaces the
flow and cuts *no* new build — the deployment keeps serving the previous graph while the
configuration looks correctly applied.

**A `check` block catches what the build gate cannot.** `acxd_application_build` validates references
only when a build is cut, so deleting or renaming a context variable without touching a flow changes
no hash, cuts no build, and silently invalidates the deployed application. `data.acxd_application_preflight`
in a `check` runs on every plan instead. It costs API calls — roughly one `GET` per flow plus three
listings — which is why it is opt-in rather than wired into every refresh.

From empty state the assertion is deferred (`Check block assertion known after apply`) because the
application id is not known yet. Against existing infrastructure it really reads, and a failure
prints as a **warning** — Terraform downgrades everything inside a `check`, including an error from
the scoped data source, so an unreachable workspace never fails an otherwise-valid plan.

## Crossing regions needs provider aliases

`region` is provider-level; there is no per-resource region. Multiple *workspaces* need no aliases,
multiple *regions* do:

```hcl
provider "acxd" {
  alias  = "canada"
  region = "ca-central-1"
}

provider "acxd" {
  alias  = "ireland"
  region = "eu-west-1"
}
```
