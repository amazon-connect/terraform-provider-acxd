---
page_title: "terraform-provider-acxd"
subcategory: ""
description: |-
  Manage agentic CX designer (ACXD) conversational applications in Amazon Connect Customer — flows, data requests, slot types, knowledge bases, applications, builds, and deployments — as Terraform resources.
---

# terraform-provider-acxd

This provider manages resources in the **agentic CX designer (ACXD) SDK** in Amazon
Connect Customer (formerly NLX): conversation flows, data requests, slot
types, knowledge bases and the articles inside them, guardrails, modalities,
secrets, roles and programmatic users — plus the **application** that ties
them together and the build, deployment and publication steps that push it live.

It also manages **live sync scripts**, which the console calls *Journeys*: steps
fired by events in a customer's browser rather than by a conversation turn, with
their own builds and deployments.

~> **The provider validates references earlier than the service does.** A build reaching
`BUILT` does not mean an application can serve — reference validation happens at Publish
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
  valid token to another region's gateway returns `401 Unauthorized`: the same response as a bad
  token, or as a `workspace_id` the token cannot reach. See the region note below.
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

`api_token` is required by every operation that calls the API, and the provider
sends no request without one. `workspace_id` is optional — it is the default for
resources that do not set their own — but with neither set, the first request fails
closed rather than sending an empty header.

`terraform validate`, `terraform providers schema`, provider loading, and a plan with
nothing to call do not require credentials. The provider configures without a token,
so a module at `count = 0` can be planned before one exists; the first API call then
fails with `api_token is required`.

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

~> **Issuing the first token needs the console; running unattended afterwards does not.**
The API operation that issues tokens, `CreateApiToken`
(`POST /sdk/programmatic-users/{userId}/api-tokens`), only accepts a caller that already holds
an account-administrator token, so the first token is issued in the Amazon Connect console.
After that, an administrator token can issue more through the API. An `acxd_live_…` token
**does not expire**, so CI holds it as a stored secret and runs unattended from then on. Do not
confuse the two credentials: the console's browser session is not the token, and pasting it
gets a `401`.

The API authenticates with this API key alone; it has no IAM (SigV4) option.

## Endpoint selection

`region` resolves the SDK gateway; `endpoint`, when set, overrides it entirely.

| set | resolves to |
|---|---|
| `region = "ca-central-1"` | `https://api.acxd.connect.ca-central-1.amazonaws.com` — the rule is the service's own, from its published endpoint rules |
| `endpoint = "…"` | exactly that URL, for a private stage the rule does not cover |
| neither | **an error.** There is deliberately no default region: a default would silently pick one |

~> **The region must match the token.** A token belongs to exactly one Amazon Connect instance in one
region. Presenting it to another region's gateway returns `401 Unauthorized`, which is also what a bad
token and an unreachable `workspace_id` return. When `workspace_id` is set on the provider, the
provider checks the token once at configure time and, on a `401`, warns with all three causes and how
to tell them apart, rather than letting every resource fail separately.

<!-- schema generated by tfplugindocs -->
## Schema

### Optional

- `api_token` (String, Sensitive) ACXD SDK API token, sent as `x-api-key`. An `acxd_live_…` API token — **not** the browser JWT, which is rejected with `401 Unauthorized`.

**It does not expire**, so a `401` is nearly always a `workspace_id` the token cannot reach or a `region` mismatch rather than a stale credential; all three failures look identical. The first token is issued in the Amazon Connect console; after that, an account-administrator token can issue more through the API (`CreateApiToken`).

Like `endpoint`, an empty string counts as supplied and does not fall back to the environment; use `null` for that. Env: `ACXD_SDK_API_TOKEN`.

Every API call needs it, and the provider sends no request without one. The provider still configures without it, so a module at `count = 0` can be planned before a token exists.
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

Two attributes are **deprecated in favor of typed attributes**. Both still work, and they will only be
removed in a major version:

| Deprecated | Use instead |
|---|---|
| `settings_json` on `acxd_application` | the typed `settings` block |
| `fields_json` on `acxd_context_variable` | the typed `type`, `schema_json` and `disallow_external_modification` attributes |

`webhook_json` on `acxd_data_request` is **not** deprecated: it is how you configure MCP and
`provider` webhooks, which the typed `webhook` block does not model.

Typing `settings` fixed a real defect rather than only improving ergonomics: `defaultFlows` hid
`flowId` and `knowledgeBaseId` references inside a string, so Terraform could not see those
dependency edges and could order operations wrongly. Typing `webhook` made
`headers[].value` individually sensitive, where previously the whole blob was
all-or-nothing, and it added plan-time validation of `method`, `implementation` and the
environment keys — an unrecognized environment name used to deploy cleanly and leave every data
request a silent no-op.

The service renamed *context attributes* to *context variables*, so the resource is
`acxd_context_variable`; the old collection path (`/sdk/context-attributes`) no longer exists.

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
  runs the delete again, up to four times in all. Deletes of other resource types,
  context variables apart, are not serialized. Two destroys against one workspace at once can still collide, and the retry is
  what covers that.

- **Creates, updates and deletes of every type are retried when the service refuses them.** Ten
  writes at a time, which is Terraform's default, are enough to get a `429` or a
  concurrent-modification `409` on any type. Both mean that the service stored nothing, so the
  provider sends the request again: up to six attempts in all for that `409`, four for a `429`.
  A create or an update is not sent again after a `5xx` or a dropped connection, because the
  service may have carried it out.

- **Context variables are written one at a time.** The service can answer `201` or `200` to context
  variable writes that overlap and store only some of them. The provider therefore creates, updates
  and deletes `acxd_context_variable` resources one after another. As with flows, that covers one
  provider process. Two applies against one workspace at the same time, two provider
  configurations for it in one apply, or an edit in the console during an apply can still lose a
  write, and the next plan then shows the missing variable or the old value.

- **Throttled and slow reads are retried.** Under load, a read can get `429 Too Many Requests`,
  which the service sends without a `Retry-After`, or take long enough to hit the client's
  60-second per-attempt timeout. `GET`, `PUT` and `DELETE` requests are retried on both, up
  to four attempts in all. After a `429` the client waits 2, then 4, then 5 seconds, each
  jittered down to as little as half.

- **Build and deploy are modeled as resources**
  (`acxd_application_build`, `acxd_application_deployment`), not as provisioners.
  A build is triggered by changing `content_hash`; a deployment is re-pointed by
  changing `build_id`.

- **A successful build and deployment does not mean the application is valid.** The
  service accepts structurally incomplete applications — for example unresolved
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
  demonstrably ran, with no documented way to distinguish ingestion lag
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
| [`acxd_guardrail`](resources/guardrail.md) | Yes |
| [`acxd_modality`](resources/modality.md) | Yes |
| [`acxd_analytics_tag`](resources/analytics_tag.md) | Yes |
| [`acxd_secret`](resources/secret.md) | Yes (no import step — the provider does not read the value back) |
| [`acxd_knowledge_base_document`](resources/knowledge_base_document.md) | Yes |
| [`acxd_knowledge_base_publication`](resources/knowledge_base_publication.md) | Yes |
| [`acxd_live_sync_script`](resources/live_sync_script.md) | Yes |
| [`acxd_live_sync_script_build`](resources/live_sync_script_build.md) | Yes |
| [`acxd_live_sync_script_deployment`](resources/live_sync_script_deployment.md) | Yes |
| [`acxd_programmatic_user`](resources/programmatic_user.md) | Yes |
| [`acxd_role`](resources/role.md) | Yes |
| [`acxd_workspace`](resources/workspace.md) | Yes — create, read, import, in-place update and delete, exercised against a live **prod** workspace. No acceptance test on purpose: the collection holds colleagues' tenancies, so the sweeper is barred from it |
| [`acxd_translation`](resources/translation.md) | Yes, for flows, Live Sync scripts and knowledge bases. Slot type translations are refused by the service today (`500`); translate those in the console |
| [`acxd_workspace_languages`](resources/workspace_languages.md) | Yes, against the sandbox workspace, whose original list the test restores |

## Data Sources

Data sources read existing resources without adopting them into Terraform state.
Use them to reference something built in the ACXD console, or owned by another
configuration.

Eight of them have an acceptance test that reads real objects in a live workspace: flow,
application by `id` and by `name`, the applications list, knowledge base by `name`, data
request, slot type, application build diff and application preflight. The name lookups read
objects created by other paths (SDK scripts and the console) rather than fixtures the test wrote
itself, which is what makes them a test of the read mapping. The other thirteen have no acceptance
test.

~> The ambiguous-name error (described below) has no test, live or otherwise: it needs two
objects sharing a name.

~> **Paging has no acceptance test.** Reading `data.acxd_workspaces` by hand against a large
account has been seen to walk past the first page, but no test in the acceptance suite depends on
it. The unit tests cover following `nextToken`, a repeated `nextToken` (which used to truncate
silently and report success), and the page cap.

Unlike the resources — which preserve state when a read is inconclusive — a data
source **fails the plan** if it cannot resolve its target. It has no prior state to
protect, so erroring is safer than interpolating nulls into your configuration. A
name that matches more than one object is also an error rather than an arbitrary
pick, because duplicate identically-named applications are a real artifact of the
service returning 500 after a successful create.

| Data source | Reads | Acceptance test |
|---|---|---|
| [`acxd_analytics_tag`](data-sources/analytics_tag.md) | One analytics tag, by `name`. | No |
| [`acxd_application`](data-sources/application.md) | One application, by `id` or `name`. | Yes |
| [`acxd_application_build_diff`](data-sources/application_build_diff.md) | The change set between two application builds. | Yes |
| [`acxd_application_preflight`](data-sources/application_preflight.md) | An application's unresolved flow references, as data. | Yes |
| [`acxd_applications`](data-sources/applications.md) | Every application in the workspace (summary fields). | Yes |
| [`acxd_context_variable`](data-sources/context_variable.md) | One context variable, by `name`. | No |
| [`acxd_data_request`](data-sources/data_request.md) | One data request, by `data_request_id`. | Yes |
| [`acxd_flow`](data-sources/flow.md) | One flow, by `flow_id`. | Yes |
| [`acxd_guardrail`](data-sources/guardrail.md) | One guardrail, by `id` or `name`. | No |
| [`acxd_knowledge_base`](data-sources/knowledge_base.md) | One knowledge base, by `id` or `name`. | Yes |
| [`acxd_live_sync_script`](data-sources/live_sync_script.md) | One live sync script, by `id`. | No |
| [`acxd_live_sync_scripts`](data-sources/live_sync_scripts.md) | Every live sync script in the workspace (summary fields). | No |
| [`acxd_modality`](data-sources/modality.md) | One modality, by `id`. | No |
| [`acxd_programmatic_user`](data-sources/programmatic_user.md) | One programmatic user, by `id` or `name`. A lookup by `name` requires an administrator token. | No |
| [`acxd_role`](data-sources/role.md) | One role, by `id` or `name`. Requires an administrator token. | No |
| [`acxd_role_permissions`](data-sources/role_permissions.md) | The catalog of permission ids for `acxd_role`. Requires an administrator token. | No |
| [`acxd_secret`](data-sources/secret.md) | One secret's metadata, by `name`. Never the value. | No |
| [`acxd_slot_type`](data-sources/slot_type.md) | One custom slot type, by `slot_type_id`. | Yes |
| [`acxd_team`](data-sources/team.md) | The caller's team, which is an Amazon Connect instance. Requires an administrator token. | No |
| [`acxd_workspace`](data-sources/workspace.md) | One workspace, by `id` or `name`. | No |
| [`acxd_translation`](data-sources/translation.md) | One resource's translation in one language. In the main language, the resource's own text and ids. | Yes |
| [`acxd_workspace_languages`](data-sources/workspace_languages.md) | The workspace's languages. | Yes |
| [`acxd_workspaces`](data-sources/workspaces.md) | **Every workspace the API key can reach**, not just the configured one. Read the warning on that page before using it: on a shared Connect instance most of them belong to other people. | No |

To bring an existing resource under *management* rather than merely read it, use
`terraform import` — see the *Import* section on each resource page.
