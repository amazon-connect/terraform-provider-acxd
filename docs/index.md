---
page_title: "terraform-provider-acxd"
subcategory: ""
description: |-
  Manage Amazon Connect ACXD (Agentic CX Designer) conversational agents — flows, data requests, slot types, knowledge bases, applications, builds, and deployments — as Terraform resources.
---

# terraform-provider-acxd

This provider manages resources in the **Amazon Connect ACXD Platform SDK**
(*Agentic CX Designer*, formerly NLX): conversation flows, data requests, slot
types, knowledge bases and the articles inside them, guardrails, modalities,
secrets, roles and programmatic users — plus the **application** (agent) that ties
them together and the build, deployment and publication steps that push it live.

It also manages **live sync scripts**, which the console calls *Journeys*: steps
fired by events in a customer's browser rather than by a conversation turn, with
their own builds and deployments.

~> **The provider validates references earlier than the service does.** A build reaching
`BUILT` does not mean an agent can serve — reference validation happens at Publish
time in the current SDK. So `acxd_flow` checks its own graph at plan time,
and `acxd_application_build` runs a cross-resource pre-flight before cutting a
build, refusing to build on a context variable, data request, knowledge base or
flow that does not exist. `skip_preflight = true` bypasses it.

A provider instance targets **one region**, and supplies a **default workspace**. Every resource
and data source also takes its own `workspace_id`, so one configuration can span several
workspaces without aliases — including a workspace `acxd_workspace` creates in the *same* apply.

## Example Usage

```terraform
terraform {
  required_providers {
    acxd = {
      source = "amazon-connect/acxd"
    }
  }
}

provider "acxd" {
  # The region your Amazon Connect instance is in. Resolves the SDK gateway
  # https://api.acxd.connect.<region>.amazonaws.com
  region = "ca-central-1"

  # THE ONLY CREDENTIAL is the API token. Keep it out of the configuration:
  #   export ACXD_SDK_API_TOKEN="acxd_live_…"
  #
  # Optionally set a default workspace for resources that do not carry their own.
  # This is NOT a credential — a workspace id is an address, not a secret — and it
  # may be omitted entirely if every resource sets `workspace_id` itself:
  #   export ACXD_WORKSPACE_ID="…"
}
```

### Which ACXD instance am I talking to?

**Nothing in a request names it.** The provider sends exactly two headers — `x-api-key` and
`x-workspace-id` — and neither identifies an instance, an account or a team. The **token is the
binding**: it resolves to one *team*, and a team **is** an Amazon Connect instance. So there is no
instance argument to set, and no way to point one token at two instances.

Two consequences worth knowing before you debug an auth failure:

- **A token is regional.** `endpoint` must name the same region as the token's instance. Presenting a
  valid token to another region's gateway returns `401 Unauthorized` — the same response as a bad
  token, so the provider distinguishes the two cases at configure time.
- **`data.acxd_team` is the only way to see which instance you are on.** It takes no arguments, because
  there is nothing to look up by, and returns the instance ARN — whose fourth field is the region that
  `endpoint` has to match.

Multiple workspaces:

```terraform
provider "acxd" {
  alias        = "dev"
  region       = "ca-central-1"
  workspace_id = var.dev_workspace_id
}

provider "acxd" {
  alias        = "prod"
  endpoint     = var.prod_endpoint
  workspace_id = var.prod_workspace_id
}

resource "acxd_flow" "example" {
  provider = acxd.dev
  # ...
}
```

## Authentication

Credentials are read from configuration first, then from the environment.
Supplying them via environment variables is recommended so tokens never land in
`.tf` files.

```sh
export ACXD_SDK_API_TOKEN="acxd_live_…"   # the credential
export ACXD_WORKSPACE_ID="0f0e0d0c-…"     # optional default scope, not a secret
terraform plan
```

`api_token` is required before the provider will call the API. `workspace_id` is
optional — it is the default for resources that do not set their own — but with
neither set, the first request fails closed rather than sending an empty header.

`terraform validate`, `terraform providers schema`, and provider loading do not
require credentials — only operations that call the API do.

### Read this before adopting it anywhere that matters

~> **This is a static bearer key, not IAM, and that has consequences you should weigh
rather than discover.** `x-api-key` is a long-lived secret you must store, rotate and
audit yourself. It **cannot be scoped by an IAM policy or an SCP**, it does not appear
in CloudTrail as a principal, and it does not work with the keyless patterns most
platform teams have standardised on — instance profiles, IRSA, OIDC federation from
GitHub Actions or GitLab. Every other AWS-targeting Terraform run authenticates with
SigV4 through the credential chain, where no static secret needs to exist at all.

We are not presenting this as equivalent. It is what the SDK offers today, and a
security review will reasonably object to it.

~> **The credential is a bootstrap, not a fleet.** Tokens are minted per *programmatic
user* (`acxd_programmatic_user`), capped at 2 per user, and the secret is returned
exactly once. `acxd_api_token` deliberately **does not exist**: a resource for it would
persist a live credential into Terraform state, which usually lives in a shared bucket
readable by anyone who can run the pipeline. Mint tokens out of band and keep them in a
secret store.

~> **Issuing a token needs a browser once; running unattended afterwards does not.** There
is no API to mint the first token — `CreateApiToken` on the CxN gateway needs an
interactive session — so provisioning a pipeline is a manual step. But an `acxd_live_…`
token **does not expire**, so CI holds it as a stored secret and runs unattended from
then on. Do not confuse the two credentials: the browser JWT is not the token, and
pasting it gets a `401`.

**The outstanding ask is SigV4.** The prod gateway is now
`api.acxd.connect.<region>.amazonaws.com` — a standard AWS service endpoint shape, and
standard AWS endpoints authenticate with SigV4. IAM auth looks like the intended
destination rather than a wish, and it is the change that would make this provider
straightforwardly adoptable. If it lands, the provider needs an auth-mode switch and
`api_token` becomes the legacy path.

## Endpoint selection

`region` resolves the SDK gateway; `endpoint`, when set, overrides it entirely.

| set | resolves to |
|---|---|
| `region = "ca-central-1"` | `https://api.acxd.connect.ca-central-1.amazonaws.com` — the rule is the service's own, from its published endpoint rules |
| `endpoint = "…"` | exactly that URL, for a private stage the rule does not cover |
| neither | **an error.** There is deliberately no default region: a default would silently pick one |

~> **The region must match the token.** A token belongs to exactly one Amazon Connect instance in one
region. Presenting it to another region's gateway returns `401 Unauthorized` — so the provider checks
at configure time and tells you whether the problem is the token or the region, rather than letting
every resource fail separately.

<!-- schema generated by tfplugindocs -->
## Schema

### Optional

- `api_token` (String, Sensitive) ACXD SDK API token, sent as `x-api-key`. An `acxd_live_…` API token — **not** the browser JWT, which is rejected with `401 Unauthorized`.

**It does not expire**, so a `401` is nearly always a `workspace_id` the token cannot reach or a `region` mismatch rather than a stale credential; all three failures look identical. Issuing one still requires an interactive browser session — headless issuance is the outstanding launch dependency.

Like `endpoint`, an empty string counts as supplied and does not fall back to the environment; use `null` for that. Env: `ACXD_SDK_API_TOKEN`.
- `endpoint` (String) Explicit SDK gateway base URL, for a private stage the region rule does not cover: an absolute `http`/`https` URL including any stage path. **Overrides `region`.**

An empty string is rejected rather than treated as unset, so `endpoint = var.x` cannot silently fall back to `region` when `var.x` is `""` — use `null` for that. Env: `ACXD_SDK_URL`.
- `region` (String) AWS region of the Amazon Connect instance this token belongs to, e.g. `ca-central-1`. Resolves the SDK gateway `https://api.acxd.connect.<region>.amazonaws.com`.

**A token belongs to exactly one instance in one region.** Presenting it to another region's gateway returns `401 Unauthorized` — the same response as a revoked or malformed token — so this must match. `data.acxd_team` reports the instance ARN a token resolves to, and the region is that ARN's fourth field.

Either `region` or `endpoint` is required; there is deliberately no default, because a default region would silently pick one. Env: `ACXD_REGION`.
- `workspace_id` (String) Default workspace for resources that do not set their own, sent as `x-workspace-id`. Every resource and data source accepts a `workspace_id` that overrides this, so one provider instance can span several workspaces — and so a workspace created by `acxd_workspace` can be populated **in the same apply**.

May be omitted entirely if every resource sets its own. It **cannot** reference a resource created in the same apply: Terraform forbids provider configuration that depends on a computed attribute, which is precisely why the per-resource form exists.

Like `endpoint`, an empty string counts as supplied and does not fall back to the environment; use `null` for that. Env: `ACXD_WORKSPACE_ID`.

## Using this from another team or workspace

**Several workspaces need no aliases.** Set `workspace_id` per resource; the provider's value is
just the default for resources that omit it:

```terraform
provider "acxd" {
  region       = "ca-central-1"
  workspace_id = var.default_workspace_id   # the default, not a boundary
}

resource "acxd_flow" "here" {
  flow_id = "welcome"                       # uses the provider's workspace
}

resource "acxd_flow" "elsewhere" {
  workspace_id = var.other_workspace_id     # a different workspace, same provider
  flow_id      = "welcome"
}
```

**And a workspace created in the same apply is just a dependency edge**, which is the case aliases
cannot express at all — Terraform forbids provider configuration that depends on a managed
resource's computed attribute, and referencing an `acxd_*` resource from the `acxd` provider block
is a graph *cycle*:

```terraform
resource "acxd_workspace" "ws" {
  name         = "team-sandbox"
  workspace_id = var.authorizing_workspace_id   # NB: the workspace that AUTHORIZES creation
}

resource "acxd_flow" "in_new_workspace" {
  workspace_id = acxd_workspace.ws.id
  flow_id      = "welcome"
}
```

**Aliases are the right tool for several REGIONS or several tokens**, since each instance has its own:

```terraform
provider "acxd" {
  region       = "ca-central-1"
  workspace_id = var.dev_workspace_id
}

provider "acxd" {
  alias  = "other_region"
  region = "us-east-1"
  # A DIFFERENT token: this one belongs to a Connect instance in us-east-1. The
  # ca-central-1 token above would be rejected here with a bare 401.
  api_token    = var.us_east_api_token
  workspace_id = var.us_east_workspace_id
}

resource "acxd_flow" "other_welcome" {
  provider = acxd.other_region
  # …
}
```

Each instance carries its own token, so a config can span workspaces without sharing credentials.

**Flow creation needs an account-admin token.** A workspace-scoped `developer` token returns `401`
on `POST /sdk/flows`, so a least-privilege credential cannot create flows. Every new team hits this
on day one. It is raised with the service owners; until it changes, use an account-admin token for
configurations that manage flows, and prefer a scoped token for read-only or data-source-only use.

**Issuing a token is interactive; using it is not.** `api_token` must be minted from a browser
session — there is no API to mint one — so provisioning a pipeline is a manual step, done once. The
token itself **does not expire**, so CI holds it as a stored secret and runs unattended. What is
missing is not CI support but *rotation without a human*: replacing a token means going back to the
console.

**Region and endpoint.** `region` resolves the regional endpoint from the service's own endpoint
rule. There is no default: naming neither `region` nor `endpoint` fails closed rather than picking a
target, so a configuration can never write to an endpoint it did not name.

## Typed attributes vs. free-form JSON

Most of the API surface is now modeled as typed Terraform attributes. Three attributes remain
JSON-encoded strings, deliberately and permanently:

| Attribute | Resource | Why it stays JSON |
|---|---|---|
| `nodes_json` | `acxd_flow` | Flow nodes are a UUID-keyed map of 20+ polymorphic node types with recursive `childNodes`. Typing it would mean ~13 nested blocks per node, and since `nodes_json` is ForceNew there is no drift-detection benefit. The same call the AWS provider makes for IAM policy documents. |
| `properties_json` | `acxd_modality` | `ModalitySchema.properties` is a map of `ModalitySchema` — recursive. Terraform's type system cannot express a recursive nested attribute. |
| `behavior_json` | `acxd_guardrail` | A tagged union; Terraform has no union type. |

Two attributes are **deprecated in favour of typed blocks** and will be removed at v1.0. Both
forms feed one internal builder, so existing state keeps working:

| Deprecated | Use instead |
|---|---|
| `settings_json` on `acxd_application` | the typed `settings` block |
| `webhook_json` on `acxd_data_request` | the typed `webhook` block |

Typing `settings` fixed a real defect rather than only improving ergonomics: `defaultFlows` hid
`flowId` and `knowledgeBaseId` references inside a string, so Terraform could not see those
dependency edges and could order operations wrongly. Typing `webhook` made
`headers[].value` individually sensitive, where previously the whole blob was
all-or-nothing, and it added plan-time validation of `method`, `implementation` and the
environment keys — an unrecognised environment name used to deploy cleanly and leave every data
request a silent no-op.

`fields_json` is **gone**; the five resources that used it (`acxd_guardrail`, `acxd_modality`,
`acxd_context_variable`, `acxd_analytics_tag`, `acxd_secret`) are hand-typed. `acxd_context_variable`
retains `fields_json` as an escape hatch for fields the typed schema does not model.

The service renamed *context attributes* to *context variables*, so the resource is
`acxd_context_variable`; the old collection path (`/sdk/context-attributes`) no longer exists. `acxd_evaluation` has been **removed**: the evaluations domain is not
part of GA and its routes no longer answer.

Where a JSON attribute remains, prefer `jsonencode()` over a heredoc so Terraform at least
validates the syntax:

```terraform
properties_json = jsonencode({
  title = { type = "string" }
})
```

JSON attributes are compared **semantically** — key order and whitespace differences do not
produce a diff — so an imported resource does not plan a spurious change just because the service
reorders keys.

## Sensitive values and state

`webhook_json` and `fields_json` are marked `Sensitive`, which suppresses them
from CLI output. **Terraform still writes their values to state in cleartext.**
Webhook headers routinely carry shared secrets, so treat state as a secret:

- use an encrypted remote backend;
- never commit `terraform.tfstate`;
- restrict access to any CI artifact containing state.

## Operational notes

These are provider- and service-level behaviors worth knowing before your first
apply.

- **Creates that fail only because other creates are running are retried for you;
  `-parallelism=1` is not required.** Creating several flows or slot types at once can get
  any of three answers that say nothing is wrong with the request itself:

  ```text
  429 Too Many Requests
  409 ConflictException: The item was modified concurrently; please retry.
  500 exceeded the limit of conversationTrees items   (also intents items, slots items)
  ```

  After a `429` or a concurrent-modification `409` the resource's id reads as absent, so the
  failed create left nothing behind, which is why the provider sends it again.
  The `500` reads like a resource-count cap but is not one: the same resources create fine one
  at a time, so it is not a quota to ask the service to raise. The provider serializes flow
  and slot-type creates through a single mutex shared across *both* resource types — the
  failure is not per-collection, so serializing only flows moves it to `slots items` instead
  of removing it — and on those three answers makes up to four attempts in all, waiting longer
  before each retry and at least as long as a `Retry-After` header asks. The rest of your apply
  runs at full parallelism.

  Any other `409` on a slot type is not retried and is reported at once. A `409` on a
  flow is checked first: the provider reads the `flow_id`, retries the create if no flow holds
  it, and reports `Flow "<id>" already exists` only if one does. It never deletes a flow after
  a `409`.

  That mutex is in-process, **not distributed**. Two people applying different
  configurations against the same workspace at the same time can still collide, and the
  retry is what covers that.

- **Deletes of flows and slot types are serialized and retried the same way.** Deleting
  several at once, as `terraform destroy` does, can get answers that say nothing is wrong with
  the request:

  ```text
  500 InternalServerException: Failed to delete conversation flow.
  500 InternalServerException: Failed to delete slot.
  429 Too Many Requests
  ```

  After most such `500`s the item is still there, so the delete has to be sent again; after
  some it is gone, and the retry then reads `404`, which counts as deleted. The provider
  deletes flows and slot types under the same mutex as their creates, so one apply sends one
  of those writes at a time, and when the client's own retries run out it waits longer and
  runs the delete again, up to four times in all. Deletes of other resource types are not
  serialized. Two destroys against one workspace at once can still collide, and the retry is
  what covers that.

- **Throttled and slow reads are retried.** Under load, a read can get `429 Too Many Requests`,
  which the service sends without a `Retry-After`, or take long enough to hit the client's
  60-second per-attempt timeout. `GET`, `PUT` and `DELETE` requests are retried on both, up
  to four attempts in all. After a `429` the client waits 2, then 4, then 5 seconds, each
  jittered down to as little as half. The client never replays a `POST` or a `PATCH`, so most
  updates are not retried; see above for how creates are.

- **Build and deploy are modeled as resources**
  (`acxd_application_build`, `acxd_application_deployment`), not as provisioners.
  A build is triggered by changing `content_hash`; a deployment is re-pointed by
  changing `build_id`.

- **A successful build and deployment does not mean the agent is valid.** The
  service accepts structurally incomplete agents — for example unresolved
  `{Context.*}` references. Only the ACXD console's *Publish* validator catches
  those. Check publish status after a first apply.

- **A successful deployment does not mean the new build is serving.** Amazon Connect
  routes traffic by an **alias**, and the SDK exposes no alias operations at all, so the
  provider can neither read nor manage the binding that decides which build reaches
  customers. A deployment record can report the build you just deployed while an older
  build serves every conversation. Every provider read agrees with the record, so
  **`terraform plan` cannot detect this and will report no drift.** This is a different
  failure from the validity note above and the publish check does not catch it. Reported
  upstream.

  There is no first-class way to confirm a release from Terraform today. The only place
  the serving `buildId` is reported at all is `POST /sdk/logs/query` after a real
  conversation — and that surface has itself returned zero events for conversations that
  demonstrably ran (ticket c1a16132), with no documented way to distinguish ingestion lag
  from stalled ingestion. Treat an empty log query as inconclusive rather than as
  confirmation of anything.

- **Destroying or replacing a deployment can orphan a live Connect alias.**
  `acxd_application_deployment.Delete` issues a real
  `DELETE /sdk/applications/{id}/deployments/{id}`, and both `application_id` and
  `environment` are ForceNew. So `terraform destroy`, or a change to either of those two
  attributes, removes the deployment record the provider can see while the alias that
  routes customer traffic stays outside its reach — and no alias operation exists to
  check or repair the binding afterwards. Changing `build_id` is the safe path: it
  PATCHes the record in place precisely to avoid that delete-then-create sequence.

- **Destroy order.** Deleting a still-referenced flow, slot type, or knowledge
  base returns a server error. Terraform's dependency graph handles this when
  resources reference each other through attributes, but references buried inside
  JSON strings are invisible to it. If a destroy fails partway, re-run it.

- **Reads never guess.** When the service cannot confirm whether a resource still
  exists (an endpoint returning 400/403, or a failed list call), the provider
  keeps the existing state and emits a warning rather than treating the resource
  as deleted. You may see such warnings during a service degradation; they are
  deliberate.

## Resources

| Resource | Verified against a live workspace |
|---|---|
| [`acxd_flow`](resources/flow.md) | Yes |
| [`acxd_data_request`](resources/data_request.md) | Yes |
| [`acxd_slot_type`](resources/slot_type.md) | Yes |
| [`acxd_knowledge_base`](resources/knowledge_base.md) | Yes |
| [`acxd_knowledge_base_article`](resources/knowledge_base_article.md) | Yes |
| [`acxd_application`](resources/application.md) | Yes |
| [`acxd_application_build`](resources/application_build.md) | Yes |
| [`acxd_application_deployment`](resources/application_deployment.md) | Yes |
| [`acxd_context_variable`](resources/context_variable.md) | Yes |
| [`acxd_context_attribute`](resources/context_attribute.md) | Deprecated alias for `acxd_context_variable` |
| [`acxd_guardrail`](resources/guardrail.md) | Yes |
| [`acxd_modality`](resources/modality.md) | Yes |
| [`acxd_analytics_tag`](resources/analytics_tag.md) | Yes |
| [`acxd_secret`](resources/secret.md) | Yes (no import step — the API never returns the value) |
| [`acxd_knowledge_base_document`](resources/knowledge_base_document.md) | Yes |
| [`acxd_workspace`](resources/workspace.md) | Yes — create, read, import, in-place update and delete, exercised against a live **prod** workspace. No acceptance test on purpose: the collection holds colleagues' tenancies, so the sweeper is barred from it |

## Data Sources

Data sources read existing resources without adopting them into Terraform state.
Use them to reference something built in the ACXD console, or owned by another
configuration.

All seven read real objects in `datasource_acc_test.go`, run against a live workspace on
flow, application by `id` and by `name`, the applications list, the workspaces
list, knowledge base by `name`, data request, and slot type. The name lookups are covered, and
they read objects created by other paths (SDK scripts and the console) rather than
fixtures the test wrote itself, which is what makes them a test of the read mapping.

~> Two behaviors are **not** covered by that run. The ambiguous-name error (described
below) has no test at all, live or otherwise — it needs two objects sharing a name. And
the ambiguous-name error still has no test.

~> **Paging IS now exercised live**, which it was not when this page was first written. Reading
`data.acxd_workspaces` against a real account returned **53** workspaces where a single
unpaginated request returns 29 — so `dsListAll` demonstrably walked past the first page. That run also
found the reverse: a count taken from one hand-rolled request is a lower bound, not a total, and this
project had 29 recorded in several places because of it. The `httptest` cases remain, and now cover a
repeated `nextToken` (which used to truncate silently and report success) and the page cap.

Unlike the resources — which preserve state when a read is inconclusive — a data
source **fails the plan** if it cannot resolve its target. It has no prior state to
protect, so erroring is safer than interpolating nulls into your configuration. A
name that matches more than one object is also an error rather than an arbitrary
pick, because duplicate identically-named applications are a real artifact of the
service returning 500 after a successful create.

| Data source | Reads |
|---|---|
| [`acxd_flow`](data-sources/flow.md) | One flow, by `flow_id`. |
| [`acxd_application`](data-sources/application.md) | One application, by `id` or `name`. |
| [`acxd_applications`](data-sources/applications.md) | Every application in the workspace (summary fields). |
| [`acxd_data_request`](data-sources/data_request.md) | One data request, by `data_request_id`. |
| [`acxd_knowledge_base`](data-sources/knowledge_base.md) | One knowledge base, by `id` or `name`. |
| [`acxd_slot_type`](data-sources/slot_type.md) | One custom slot type, by `slot_type_id`. |
| [`acxd_workspaces`](data-sources/workspaces.md) | **Every workspace the API key can reach** — not just the configured one. Read the warning on that page before using it: on the account this was written against it returned 53 workspaces — all on the same Connect instance, most created by other people. |

To bring an existing resource under *management* rather than merely read it, use
`terraform import` — see the *Import* section on each resource page.
