# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Because this provider manages live conversational applications, note the versioning promise in
[CONTRIBUTING.md](CONTRIBUTING.md): **attribute names and types are part of the public interface.**
Renaming or retyping an attribute breaks existing state and is a major-version change.

## [Unreleased]

## [1.9.2] - 2027-01-01

### Fixed

- `acxd_context_variable`: creating or updating several at once no longer loses some of them. The service reports
  success for context variable writes that overlap but stores only some, so the apply succeeded and the next plan
  created or changed the missing ones again. The provider now writes them one at a time.
- An apply no longer fails with `409 The item was modified concurrently; please retry.` or `429 Too Many Requests`
  because Terraform writes several resources at once. The provider retried these only for flows and slot types. It
  now retries them for every create, update and delete, because the service stores nothing when it gives either
  answer.

## [1.9.1] - 2027-01-01

### Fixed

- Removing an optional attribute from a configuration now settles. The plan used to show the removal, the apply
  reported success, the service kept the value, and the next plan showed the same removal again.
  - These are now cleared, as the plan says: `description` on `acxd_application`, `acxd_guardrail`,
    `acxd_knowledge_base` and `acxd_slot_type`; `tags` on `acxd_knowledge_base_article` and `acxd_workspace`;
    `metadata` on `acxd_live_sync_script`; `customer_metadata_json` on `acxd_knowledge_base_document`.
  - The API cannot clear these, so omitting one now keeps the current value and plans no change: `description` on
    `acxd_flow`, `acxd_role`, `acxd_secret`, `acxd_application_deployment` and `acxd_live_sync_script_deployment`;
    `request_schema` and `response_schema` on `acxd_data_request`; `schema_json` on `acxd_context_variable`.
    Setting one to `""` where a value exists fails at plan time and says why. On `acxd_application_deployment`, each
    apply of the repeated removal redeployed the build.
  - These also keep the current value when omitted, and state now shows it: `active` and `integration_type` on
    `acxd_guardrail`, `disallow_external_modification` on `acxd_context_variable`, `llm_json` on
    `acxd_knowledge_base`. Removing `active = false` used to show the setting going away while the guardrail stayed
    off. Set `active = true` to turn it on.
- `acxd_role` without `type` can be created again. The service now assigns `studio`, and the apply failed with
  "Provider produced inconsistent result after apply".
- `acxd_context_variable` without `schema_json` no longer plans a change on every run. The service assigns a schema,
  and the provider planned its removal.
- `acxd_flow.ai_description = ""` clears the AI description in place. The provider refused it, because the service used
  to ignore it.

## [1.9.0] - 2026-12-31

### Added

- `acxd_guardrail` and its data source: `fallback_behavior`, what the application does when a check fails or times
  out: let the message through (`continue`) or send the conversation to a flow (`routeToFlow` with `flow_id`), and
  the state to change either way (`state_modifications_json`). Omitted, it keeps the current fallback, including one
  set in the console. Once declared, it sets all three fields. A `routeToFlow` with no `flow_id`, which the service
  accepts, is refused at plan time.
- `acxd_guardrail` and its data source: `model_type`, the model an `llmJudge` rule uses. Omitted, the service chooses
  one on create and an existing guardrail keeps its own.

### Fixed

- Editing an `acxd_guardrail` no longer shows every rule's `id` as `(known after apply)`. A rule keeps its id across
  updates, as before, and the plan now says so.

### Changed

- Documentation: the service no longer returns secret values or webhook header values on read, and it now
  refuses a plaintext OAuth `client_secret`. The provider still removes such values itself. Importing a data
  request cannot bring back the short header references `{Context.name}` and `{System.name}`, as 1.7.0 said it
  would, because the service no longer returns them. The longer forms, `{name:NLX.Context}` and
  `{System.name:NLX.System}`, are imported.
- The provider now tracks public SDK v0.10.0. The new model `openai.gpt-5.6-terra` can be used in `acxd_flow` nodes and
  as a guardrail's `model_type`, and the new state modification type `system` in the `state_modifications_json` of
  guardrails and live sync scripts. Guardrail events are runtime telemetry, so the provider does not manage them.

## [1.8.0] - 2026-12-23

### Added

- `acxd_knowledge_base` and its data source: `response`, how the knowledge base answers: `k` (how many passages
  are retrieved, top-k), `min_confidence_score`, `summarize`, `temperature` and `top_p`. Changed in place and
  refreshed on read. Omitted, each field keeps the knowledge base's current value: the provider sends every
  field it knows, because the service resets `minConfidenceScore` to 10 when an update leaves it out. The API
  cannot clear these settings in place.

## [1.7.1] - 2026-12-23

### Fixed

- `acxd_flow.metadata = {}` clears the flow's folder path and tags. It used to send an empty object, which the
  service ignores, so nothing was cleared and every plan showed the same change. A declared `metadata` now sends
  both fields, so one it leaves out is cleared too.

## [1.7.0] - 2026-12-23

### Added

- `acxd_flow` and its data source: `slot_types[].ai_description`, the text a generative journey reads to know what to
  capture into the slot.
- `acxd_flow` and its data source: `metadata` (the flow's folder `path` and `tags`), `context_variables`, `mcp_json`,
  and `slot_types[].regex` and `slot_types[].examples`. Each is refreshed on read and kept when omitted; the
  flow-level ones change in place.

### Fixed

- Creating or replacing a flow no longer silently drops its slots' AI descriptions. A replacement of a flow whose slot
  has one that the configuration does not set is now refused at plan time, naming the slot.
  Contributed by @gabrielmdsv (#27).
- Replacing a flow no longer silently drops its metadata, context variables, MCP configuration, or its slots'
  regex and examples. A node edit replaces a flow, so before this any node edit to a flow organized or configured
  in the console erased them. A replacement that would drop one the configuration does not set is now refused at
  plan time, with the line to add.
- Importing a data request keeps exactly the documented header references (`{name:NLX.Secret}`, `{Context.name}`,
  `{name:NLX.Context}`, `{System.name}`, `{System.name:NLX.System}` and `{request.path:NLX.Variable}`) and drops
  every other value. `{Context.name}` and `{System.name}` used to be dropped, so the first plan after an import
  showed a change to put them back. An OAuth client secret is kept only as a `{name:NLX.Secret}` reference.

## [1.6.0] - 2026-12-22

### Added

- `acxd_slot_type` and its data source: `values[].skip_training`, `values[].skip_translation` and
  `values[].choice_payload`. Omitted, each keeps the value the service holds for the entry with the same
  `value`.
- `acxd_guardrail`: `rules[].state_modifications_json` and `rules[].analytics_tags` (the rule's own `tags`).
  Omitted, each keeps the value the service holds for the rule with the same `name`.
- `acxd_modality`: `items_json`, the element schema of an array modality. Required when `type = "array"`.

### Fixed

- Updating a slot type no longer erases its values' `choicePayload`, `skipTraining` and `skipTranslation`
  when they were set outside Terraform. The service replaces `values` as a whole, so the update now reads
  what it holds first and carries over every field of each value the configuration does not set.
- Updating a guardrail no longer erases its rules' `stateModifications` and `tags` when they were set
  outside Terraform. Same cause and same fix, matched by rule name.
- An array modality can be created and updated. The service requires `schema.items`, which the provider
  had no way to send, so every update failed with `400 schema.items is required.`
- `acxd_live_sync_script` step and variation `tags`, and `acxd_live_sync_script_deployment.analytics_tags`,
  are sent as `{ label }` objects. They went out as plain strings, which the service refuses with
  `400 steps[0].tags[0] must be an object.`

## [1.5.0] - 2026-12-20

### Added

- `acxd_slot_type` and the `acxd_slot_type` data source: new `main_language_code`, the language the
  values are written in. It defaults to `en-US` on create, shown in the plan. On an existing slot type,
  omitting it keeps the current value, including none. Changing it updates the slot type in place.

### Fixed

- `acxd_translation`: slot type translations now work.
  - The service fails every translation write for a slot type stored without a main language, with
    `500 Failed to update translations.` Every slot type created through the API without one has
    none, including those created by earlier versions of this provider.
  - New slot types get `en-US` unless configured. For an existing one, set `main_language_code`.
  - `acxd_translation` now refuses to write to a slot type that has no main language, and says how to
    fix it, instead of failing with the bare `500`.
  - The documentation no longer says to translate slot types in the console.
  - Verified live: an es-US slot type translation written and read back.

## [1.4.4] - 2026-12-20

### Security

- `acxd_data_request`: importing a data request, and the `acxd_data_request` data source, no longer
  copy webhook header values or a plaintext OAuth client secret into state.
  - The service now returns both in plaintext whenever a data request is read or listed, to any
    caller allowed to read it, including the predefined read-only role. That would have put webhook
    shared secrets into Terraform state.
  - The issue has been reported to the service team.
  - Placeholder references such as `{name:NLX.Secret}` are still copied, because they name a secret
    rather than hold one.
  - State written by an earlier version keeps those values until the data source is read again or the
    resource is imported again. Rotate any secret that reached state.

### Changed

- `SECURITY.md` and the documentation no longer say the service never returns secret and header
  values. They now describe what the provider keeps out of state, and recommend referencing webhook
  header secrets as `{<name>:NLX.Secret}` so the data request holds only the reference.

## [1.4.3] - 2026-12-19

### Changed

- `acxd_role` and `acxd_programmatic_user`: changing `workspace_id` now updates in place instead of
  replacing the resource. Both belong to the account, not to a workspace, so the attribute only
  chooses the `x-workspace-id` header their requests carry. Adding it no longer swaps the role or the
  user.
- `acxd_role`: a read refused because the token is not an account administrator, the service's `403`
  "This operation requires administrator access", now gets its own warning that says so and that drift
  on the role cannot be checked. State is kept, as before.

### Fixed

- `acxd_role`: 1.4.2 described the wrong cause, and its fix never applied.
  - A token scoped to one workspace is refused with `401` on a role read only when the request carries
    no `x-workspace-id`. That happens when neither the role nor the provider block sets
    `workspace_id`.
  - With the header, the service answers `403`, which was already a warning.
  - 1.4.2's `GET /sdk/team` check is removed, because it ran without the header too.
  - The `401` error, for `acxd_role` and `acxd_programmatic_user`, now says when the request carried no
    `x-workspace-id` and to set `workspace_id`. The `acxd_role` documentation says the same.

## [1.4.2] - 2026-12-19

### Fixed

- `acxd_role`: refreshing a role with a token that holds only a workspace role, such as a
  least-privilege plan token, no longer fails the plan. The service answers such a token with
  `401 Unauthorized` when it reads a role, the same reply it gives a bad token. On a 401 the provider
  now checks the token with one `GET /sdk/team`. If that shows the token is valid, the read becomes a
  warning and state is kept; if the token is rejected there too, the read is still an error.

## [1.4.1] - 2026-12-18

### Changed

- `acxd_flow`: warns at plan time about a `user_input`, `user_choice` or `intent_capture` node with
  an edge that has no conditions. The conversation follows such an edge as soon as it reaches the
  node, so the node never waits for the customer (verified through Amazon Connect). The warning shows
  a catch-all condition to use instead, and the `acxd_flow` documentation explains how to make a node
  wait when it is reached partway through a turn.
- `acxd_flow`: the warning about a `basic` node whose next step has no node now also covers a `basic`
  node with no `childNodes` at all. The runtime treats both the same way: the conversation falls into
  the application's fallback reply. A flow used as an MCP tool is the exception, and the warning
  says so.

### Fixed

- `examples/full`: the main menu now waits for the customer.
  - Its question had an edge with no conditions, so in a live chat it routed an empty reply instead
    of waiting. It now waits for a new reply whether it is reached on a fresh turn or partway through
    one, after authentication or on the way back from another flow, using a new context variable,
    `tfpExampleLastUtterance`.
  - The menu now routes with Claude Haiku 5.5 instead of Amazon Nova 2 Lite, which sent 3 of 5 test
    requests to the wrong flow.
  - The escalation and goodbye flows now end on an `end` node instead of falling into the fallback
    reply.
  - Verified through Amazon Connect with the same menu and stand-in flows: three requests in one
    conversation, each routed correctly and followed by the menu waiting again.

## [1.4.0] - 2026-12-18

### Added

- `acxd_data_request`: OAuth 2.0 client credentials, from public SDK v0.8.0.
  - `webhook.implementation = "oauth"` with the new `webhook.oauth` block (token endpoint, client
    id, client secret, scopes, client auth method) creates a data request that holds the
    credentials. It is not called itself.
  - The new `webhook.oauth_data_request_id` links an `external` data request to it. ACXD then
    fetches an access token and sends it as that request's `Authorization: Bearer` header.
  - Both import into the typed `webhook` block.
- `acxd_data_request`: plan-time checks for OAuth, because the service accepts all of these on
  write:
  - **Errors:** a `client_secret` that is not a `{<name>:NLX.Secret}` reference to an
    `acxd_secret` (the service would store a plaintext secret as written and return it on every
    read, and fails it at conversation time); a token endpoint that is not `https://`;
    `implementation = "oauth"` with no `oauth` block; an `oauth_data_request_id` that is not a
    valid data request id. The secret check never prints the value.
  - **Warnings:** an `oauth` block on a non-`oauth` webhook; `oauth_data_request_id` on a data
    request that is not `external` or `mcp`; an `Authorization` header beside
    `oauth_data_request_id`, which the token replaces.

### Changed

- The provider now tracks public SDK v0.8.0. Its new export operations (`ExportResource`,
  `GetResourceExport`) start and read a one-off download, which is a command rather than
  configuration, so the provider does not cover them.

## [1.3.2] - 2026-12-18

### Added

- `acxd_knowledge_base_document`: new read-only `updated_at` attribute, the time the service last
  changed the document, as reported by the knowledge base document listing. It is null when the
  service does not report it.

### Fixed

- `data.acxd_translation`: reading a resource in its main language right after it was created could
  return an empty translation, because the service fills in a resource's own text about a second
  after the write. An empty main-language read is now retried for up to about 10 seconds. Reads in
  other languages are not retried, since an empty translation is a normal answer there.
- Examples: every example flow now ends on an `end` node. They ended with a `basic` node whose next
  step named no node, which builds and deploys but, verified through Amazon Connect, answers every
  chat with the application's fallback reply ("I'm experiencing some technical difficulties")
  instead of the flow's messages. A configuration copied from an example should end its flows the
  same way.

### Changed

- `acxd_flow`: warns at plan time about a `basic` node with a `childNodes` entry that has no
  `nodeId`, naming the node and showing the `end`-node fix. It is a warning because the service
  accepts the graph.


## [1.3.1] - 2026-12-18

### Fixed

- `acxd_application_deployment`: a deployment whose `language_codes` include a language its build was
  not built with is now refused before it is sent, with a message naming the language and the
  build's languages. The service accepted such a deployment and then failed it with no reason on
  the record. The check reads the build; if the build cannot be read, the deployment proceeds as
  before.

### Changed

- `acxd_translation`: the documentation now says which language a conversation uses (the Amazon
  Connect contact's language, set by the contact flow's Set voice block), that a missing
  translation falls back to the main language's text, and that the workspace's languages do not
  change what a deployed application serves. All three were verified end to end through Amazon
  Connect.

## [1.3.0] - 2026-12-18

### Added

- `acxd_translation`: the translated content of one resource in one language: a flow's messages, a
  Live Sync script's steps, or a Q&A knowledge base's articles (and a slot type's values, which the
  service currently refuses). It owns the whole translation for that resource and language, because
  the service replaces it on every write. It refuses a translation of the resource's main language,
  which the service accepts and ignores, and it warns about ids the resource does not have and about
  a language the workspace has not enabled. Include its `translations_json` in the application
  build's `content_hash`, because translations ship in the build. Add
  `replace_triggered_by = [<the resource>]`, because a translation is lost when its resource is
  replaced.
- `acxd_workspace_languages`: the languages a workspace supports. Destroying it leaves the languages
  as they are, because a workspace always keeps at least one. It never runs the console's "Apply
  languages", which rewrites every flow's, Live Sync script's and knowledge base's `language_codes`
  and would show as drift on each one Terraform manages. It warns when the list leaves out a
  resource's main language.
- `data.acxd_translation` and `data.acxd_workspace_languages`: read a translation or a workspace's
  languages without managing them. Read in the resource's main language, `data.acxd_translation`
  returns the resource's own text with every id, which are the ids `acxd_translation` takes.

### Fixed

- `acxd_application_build`, `acxd_application_deployment`, `acxd_slot_type`,
  `acxd_knowledge_base`, `acxd_knowledge_base_article`: an in-place update no longer plans the
  computed `id` as unknown. That made everything referencing it plan an update too, for example
  every article of an updated knowledge base.
- `acxd_workspace`: the documentation now says names are unique per Amazon Connect instance. A
  second workspace with a name already in use fails with `409`.

### Changed

- `acxd_data_request`: the documentation now notes that the service checks a webhook URL's host when
  the data request is written, and that an unresolvable host fails with `500` "Unable to validate
  URL target; request blocked."

## [1.2.6] - 2026-12-18

### Fixed

- `acxd_workspace`: a refresh now sends the workspace's own id as `x-workspace-id` when neither the
  resource nor the provider sets `workspace_id`, instead of sending no workspace header. A
  configuration that creates its own workspace cannot set the provider's `workspace_id`, and a token
  scoped to that workspace, such as one used for merge-request plans, needs the header to read it.
  Administrator tokens read the workspace either way, so nothing changes for them.

## [1.2.5] - 2026-12-11

### Security

- Requires Go 1.26.12 or later (the floor in `go.mod`, which `install.sh` builds with) and updates
  `golang.org/x/net` to v0.64.0. They fix GO-2026-7049, GO-2026-7051 and GO-2026-7052 in `net/http`
  and `golang.org/x/net`, which `govulncheck` reports as reachable from the provider's HTTP client in
  builds on earlier versions.

## [1.2.4] - 2026-12-09

### Fixed

- Provider: a missing `api_token` no longer fails provider configuration. Terraform configures the
  provider whenever a module uses it, even at `count = 0` with nothing in state, so such a plan
  failed with `api_token is required` although it had nothing to call. The provider now configures
  without a token and sends no request without one: the first operation that calls the API fails
  with the same message. This is what the documentation already described.

## [1.2.3] - 2026-12-08

### Fixed

- `acxd_data_request`, `acxd_application`, `acxd_secret`, `acxd_programmatic_user`,
  `acxd_context_variable`: `terraform validate` no longer rejects a configuration in which two
  mutually exclusive attributes are both unknown, as in `webhook = x == null ? null : {...}` beside
  `webhook_json = x_json` from a module input. Such a check now waits until the values are known;
  a configuration that really sets both is still rejected, at plan when the values are known, or at
  apply before any request is sent.

## [1.2.2] - 2026-12-08

The same provider as 1.2.1, which was not published on GitHub, so this is the first GitHub release
with the 1.2.1 changes below. It also removes an unused test helper.

## [1.2.1] - 2026-12-08

### Fixed

- `acxd_slot_type`: an omitted `sensitive` now keeps the slot type's current value on update,
  instead of being sent as `false`.
- `acxd_modality`: `is_sensitive` is now Optional and Computed. A read adopts the service's value,
  and an update keeps it when the configuration omits it.
- `acxd_slot_type`, `acxd_modality`: a replacement that would recreate a sensitive resource without
  the setting is now refused at plan time.
- `acxd_slot_type`, `acxd_modality`, `acxd_data_request`: with `sensitive` or `is_sensitive`
  omitted, a create, including one that replaces the resource, now plans it as `false` instead of
  `(known after apply)`.
- `acxd_data_request`: new `sensitive` attribute. A read adopts the service's value, and an update
  keeps the data request's current value when the configuration omits it, instead of sending none,
  which the service stores as `false`. An update also keeps each webhook header's `sensitive` flag
  when the configuration leaves it out, through either `webhook` or `webhook_json`. A
  `workspace_id` change is refused at plan time while the data request is sensitive and
  `sensitive` is omitted.
- `acxd_data_request`: `request_schema` and `response_schema` are now sent as written, including
  `isSensitive`, which the provider used to remove from both on every write. An update also keeps
  an `isSensitive` the configuration leaves out, such as one set in the console.
- `acxd_data_request`: a typed `webhook` built wholly or partly from another resource's output now
  plans. Validation decoded the whole block into fixed types, so an unknown `webhook`,
  `flow_module`, `headers` list, `environments` map, or `environments` or
  `flow_module_environments` entry failed the plan with "Value Conversion Error". The typed checks
  still run at plan time when only a value such as `url` or `module_id` is unknown. When a whole
  object, list or map is unknown they run during apply instead, after the resources it depends on
  are created and before any request reaches the service. A single `headers` element known only
  after apply still fails, in terraform-plugin-framework's own required-attribute check; build the
  element in configuration with an unknown `value` instead.
- `acxd_data_request` import documentation: the note said the typed block cannot model flow-module
  webhooks. It can, through `flow_module`. Flow-module and MCP webhooks, and any webhook carrying a
  field the typed block does not model, such as `provider`, still import into `webhook_json`.
- `acxd_guardrail`, `acxd_flow`, `acxd_application`, `acxd_programmatic_user`: `terraform validate`
  and `terraform plan` no longer fail with "Value Conversion Error" when a nested list or object,
  such as `rules`, `slot_types`, `flow_ids` or `workspace_roles`, comes from a variable, a module
  input or another resource. The configuration checks still run on every value that is known.
- Provider: an API token that is not an account administrator no longer gets a warning at
  configure time. The configure-time check calls `GET /sdk/team`, which only accepts an
  administrator, so every workspace-scoped or read-only token was told that "any resource that
  reads or writes will fail".
- Documentation: the provider index lists every resource and data source and says which have an
  acceptance test; it, the README and SECURITY.md describe pagination coverage the same way; and the
  token section says the first token comes from the console and later ones can be issued through
  `CreateApiToken` with an administrator token.

### Changed

- `acxd_slot_type`, `acxd_modality`: removing `sensitive` or `is_sensitive` from the configuration
  now keeps the current value. Set it to `false` to turn it off.

## [1.2.0] - 2026-12-03

### Added

- `acxd_guardrail`: conditional detection. `method = "conditional"` with the new `conditions_json`
  matches a rule on conversation data, as an OR of up to 10 groups that each AND up to 10 conditions,
  in the same condition shape flows use. A conditional rule without conditions, or conditions on any
  other method, fails at plan time with the service's rule rather than at apply.

## [1.1.1] - 2026-12-02

### Fixed

- `acxd_guardrail`: the documentation and example for `behavior_json` showed the behavior wrapped in a
  per-action key (`{ modifyBehavior = { message = "…" } }`), which the service rejects with
  `rules[0].enforcement.behavior.message is required`. They now show the fields directly
  (`{ message = "…" }`), and a configuration that still uses the wrapper fails at plan time with a
  message saying what to write instead.

## [1.1.0] - 2026-11-23

### Fixed

- `acxd_application`: editing an application no longer replaces its builds and deployments. Its
  `id` was planned as "known after apply" on every update, and builds and deployments are replaced
  when their `application_id` changes. So any edit, a new `description` or a settings change,
  replaced the application's builds and deployments. The `id` now keeps its value, as every other
  resource's `id` already did.
- `acxd_application`: an application declared with more than one language is now created with all
  of them. The service's create operation keeps only `en-US`, whatever languages the request lists.
  The provider now checks the languages after creating an application, re-sends them as an update
  if any are missing, and fails the create, naming them, if one is still absent.
  With the typed `settings` block, 1.0.0 recorded the configured languages in state anyway, so the
  application ran English-only and no later plan showed a diff. To find one, look for the warning
  "Application settings changed outside Terraform" naming `languageCodes` in `terraform plan`. To
  repair it after upgrading, change its `description` and apply: an update re-sends every
  configured setting, and with the fix above it no longer touches the build or deployment. Or add
  the languages in the console. With `settings_json`, the missing languages already showed as a
  diff, and a normal apply fixed them.
- `acxd_application`: the "Application settings changed outside Terraform" warning no longer
  appears on every refresh for configurations that set an integer setting (`thresholds`,
  `conversation_ttl`), and it now says correctly that an apply with no other change does not
  restore the configured values.

### Added

- Language fields accept the 23 language codes added to agentic CX designer in November 2026:
  `af-ZA`, `bn-IN`, `cy-UK`, `en-AB`, `en-WL`, `fa-IR`, `ga-IE`, `gl-ES`, `he-IL`, `hy-AM`, `km-KH`,
  `kn-IN`, `lo-LA`, `ml-IN`, `mr-IN`, `si-LK`, `so-SO`, `su-ID`, `ta-IN`, `te-IN`, `tl-PH`, `xh-UK`
  and `zu-ZA`. 1.0.0 rejected them at plan time, so an application that already used one could not
  be managed. This covers every language field: application settings, flows, knowledge bases, live
  sync scripts and deployments.

## [1.0.0] - 2026-11-20

Initial public release: an infrastructure-as-code option for agentic CX designer (ACXD) in Amazon
Connect Customer.

### Security

- Requires Go 1.26.11 or later (the floor in `go.mod`, which `install.sh` builds with). It fixes
  GO-2026-6859 in `net/http`, an HTTP/1 server crash. The provider runs no HTTP server, so it was not
  exposed, but `govulncheck` reports it for any build on an earlier Go.
- Error messages that quote the service's error response redact any field named like a credential
  (an API key, token, secret, password, authorization or value) before quoting it, because those
  messages reach terminals and CI logs. Found by the CSE security scan.
- Write-only arguments keep the secrets you supply out of Terraform state (Terraform 1.11 or later):
  `acxd_secret.value_wo` and, for webhook headers in the typed `webhook` block, `value_wo`. Terraform
  never stores them in plan or state; bump the matching `value_wo_version` to send a new value. The
  existing `value` attributes remain for older Terraform versions; set exactly one of the pair.
- The API client sets TLS 1.2 as its minimum explicitly, rather than relying on Go's default, so a
  server offering only TLS 1.0 or 1.1 is refused.
- The provider no longer derives an endpoint for a China or isolated-partition region, whose
  endpoints do not end in `.amazonaws.com`; set `endpoint` explicitly there. Commercial and GovCloud
  regions are unchanged. Found by the CSE security scan.
- The API client never follows HTTP redirects. Go copies custom headers such as `x-api-key` to a
  redirect target, even on another host, so a 3xx from a misconfigured `endpoint` or a proxy would
  have sent the API token there. A redirect is now an error naming the target.

### Fixed

- `acxd_flow` and `acxd_slot_type`: deletes now run one at a time under the mutex creates already
  use, and a delete that still gets `429 Too Many Requests` or a `5xx` after the client's own
  retries is run again with the create retry's longer waits, up to four times. Deleting 10 or more
  flows and slot types at once returned `500 InternalServerException` ("Failed to delete
  conversation flow." or "Failed to delete slot."), and under heavier load `429`, and one of two
  `terraform destroy` runs against one workspace failed on a `429` once the client's retries ran
  out. A `404` on any attempt still counts as deleted.
- Reads and other idempotent requests (`GET`, `PUT`, `DELETE`) that the service holds past the
  client's 60-second per-attempt timeout are now retried. Go reports that timeout as
  `context deadline exceeded (Client.Timeout exceeded while awaiting headers)`, which matches
  `context.DeadlineExceeded`, and the client treated every such error as final, so a refresh failed
  on one slow read. A deadline the caller's context sets still stops the retries, and a `POST` is
  still never replayed.
- A `429 Too Many Requests` without `Retry-After` now waits longer before each retry: 2 seconds
  doubled per retry and capped at 5, with the upper half jittered, so the three retries span 5.5 to
  11 seconds instead of 0.35 to 3.5. Reading 80 flows and slot types at once, a `429` took up to
  8.3 seconds to clear, and the service's `429` names no `Retry-After`. Other retried failures keep
  the shorter backoff.
- `acxd_live_sync_script_deployment`: a deployment still `scheduled` when the 5-minute wait runs out
  now fails the apply, on create and on update. It was written to state while the apply reported
  success. Found by the CSE security scan.
- `acxd_knowledge_base_publication`: a publication still `scheduled` when the create timeout runs out
  now fails the apply instead of reporting success. Raise `timeouts.create` to wait longer. Found by
  the CSE security scan.
- `acxd_role`: removing `permissions` from a configuration that managed them now revokes the grants.
  The update used to omit the field, so every grant stayed in force while state reported none. Found
  by the CSE security scan.
- `acxd_application`: after a server error on create, the provider adopts an application only if it
  appeared during that create and is the only one that did. It used to adopt the last application
  with the same name, which could be one that already existed, built in the console or by another
  configuration, so a later destroy would have deleted it. Found by the CSE security scan.
- `acxd_flow` and `acxd_slot_type`: a create that gets `429 Too Many Requests`, or
  `409 ConflictException` with the message "The item was modified concurrently; please retry.", is now
  retried with the existing attempt and backoff limits, waiting at least as long as a `Retry-After`
  header asks. Creating 20 or more flows and slot types at once returned both, and the id read as
  absent afterwards, so the failed create left nothing behind. Any other `409` on a slot type is still
  reported at once.
- `acxd_flow`: a `409` on create is no longer reported as `Flow "<id>" already exists` with import
  advice before the provider knows a flow holds the id. The provider now reads the `flow_id` after a
  `409`: it retries the create if no flow holds the id, reports `already exists` only if one does, and
  stops with an error if the read fails. It still never deletes a flow after a `409`. Import is
  suggested for a flow that appeared during the create only when every node it holds is one the
  configuration sends.
- `acxd_flow`: a retried create no longer says an earlier attempt deleted a partial flow when no
  attempt sent a delete, nor that the provider sent no delete when an earlier attempt did.
- `acxd_flow`: a failed create no longer deletes a flow that already holds its `flow_id`. The
  cleanup meant for the partial flow a failed create can leave behind ran after every failure, a
  `409` included, so a replacement under `create_before_destroy` deleted the flow it was replacing,
  and a configuration declaring a `flow_id` another configuration manages deleted that flow. The
  provider now checks the id before each create, refuses with `Flow "<id>" already exists` when it is
  taken, and deletes only after a validation error, a server error or a dropped connection on a
  create whose id it had just found free, and then only a flow holding nodes that create sent and no
  others. Found by live tests and the CSE security scan.
- `acxd_flow`: a replacement no longer silently re-creates a flow without its AI description and
  with its main language only. A plan that would do that, or would reset `untrained`,
  `main_language_code` or a slot's `sensitive` that the configuration does not set, now fails and
  prints the lines to add. Found by live tests. The check cannot see a replacement Terraform forces
  with no change to the flow: under `terraform apply -replace`, a `replace_triggered_by` trigger or a
  taint the plan shows each reset instead, so declare `ai_description` and `language_codes` on any
  flow that uses `replace_triggered_by`.
- `acxd_flow`: changing `main_language_code` keeps the flow's other languages; it used to reset
  `languageCodes` to the new language alone.
- `acxd_flow`: an in-place update no longer writes `untrained = true` and
  `main_language_code = "en-US"` into state for a flow whose configuration omits them, and no longer
  replaces a flow whose `slot_types` entry omits `sensitive`.
- `acxd_knowledge_base_publication`: a publication without `version` no longer republishes on every
  apply. The service assigns a label (`v.1.0`) when none is sent, and the next plan wanted to replace
  the publication to clear it; `version` is now Optional and Computed. Found by the live acceptance run.
- `acxd_data_request`: importing a data request whose webhook the typed `webhook` block cannot
  represent (flow-module, MCP, `provider`) now fills `webhook_json` verbatim. It used to fill the
  typed block and drop that configuration, so the next apply overwrote the webhook without it.
- `acxd_application_deployment`: a deployment that ends in status `failed` now fails the apply. It
  was written to state as `failed` while the apply reported success. Found by the CSE security scan.
- `acxd_live_sync_script_build`: a build that ends in any status other than `BUILT` (for example
  `FAILED`, or still `PENDING` when the create timeout runs out) now fails the apply instead of
  reporting success. Found by the CSE security scan.
- `acxd_application_deployment`: creating or updating a deployment no longer fails with "Provider
  returned invalid result object after apply": `deployment_alias` is now settled from the deployment
  record after every write.

### Removed

- `acxd_application.settings.lifecycle_hooks`: the ACXD SDK model removed lifecycle hooks on
  2026-10-14, so the attribute would have been sent and silently ignored. Existing state that has it
  loads without error.

### Changed

- `acxd_flow`: a plan that replaces a flow (a change to `nodes_json`, `slot_types`, `flow_id` or
  `workspace_id`) fails when the new flow would differ from the current one in a value the
  configuration does not set: an AI description, languages beyond the main one, `untrained = false`,
  a `main_language_code` other than `en-US`, or a slot's `sensitive = true`. Declare the values to
  carry them over. Flows created by this provider with its defaults are unaffected. A replacement
  forced by `terraform apply -replace`, `replace_triggered_by` or a taint bypasses this check.
- `acxd_flow`: `ai_description = ""` on a flow that has an AI description fails at plan time,
  because the ACXD API cannot clear one in place.
- `acxd_flow` sends a `GET` for its `flow_id` before each create, and `create_before_destroy` fails
  safely with `Flow "<id>" already exists` unless the replacement also changes `flow_id` or
  `workspace_id`. That includes a flow that inherits `create_before_destroy` from a resource that
  depends on it, such as an `acxd_application` that lists the flow and sets it.
- `acxd_flow`: the plan for a new flow shows `untrained`, `main_language_code`, `language_codes`,
  `ai_description` and each slot's `sensitive` as values instead of "known after apply".
- `acxd_data_request.webhook_json` is no longer deprecated: it is the supported way to configure
  flow-module data requests (generally available 2026-10-27) and MCP webhooks, which the typed
  `webhook` block does not model. Prefer the typed block for `external` and `inline-static`.
- `acxd_knowledge_base.type` documents the new `connectKnowledgeBase` type.

### Added

- **21 resource types**: `acxd_workspace`, `acxd_application`, `acxd_application_build`,
  `acxd_application_deployment`, `acxd_flow`, `acxd_data_request`, `acxd_slot_type`,
  `acxd_context_variable`, `acxd_knowledge_base`, `acxd_knowledge_base_article`,
  `acxd_knowledge_base_document`, `acxd_knowledge_base_publication`, `acxd_guardrail`,
  `acxd_modality`, `acxd_secret`, `acxd_analytics_tag`, `acxd_role`, `acxd_programmatic_user`,
  `acxd_live_sync_script`, `acxd_live_sync_script_build` and `acxd_live_sync_script_deployment`.
  Every one is importable, so an application built in the console can be brought under Terraform.
- **21 data sources**, including `acxd_application_build_diff` (what a candidate build changes before
  you promote it) and `acxd_application_preflight` (whether every reference in an application's flows
  resolves, readable on every plan from a `check` block).
- **Per-resource `workspace_id`**, so one configuration can manage several workspaces — including a
  workspace created in the same apply — without provider aliases.
- **Plan-time flow validation** on `acxd_flow` and a **cross-resource pre-flight** on
  `acxd_application_build`, which refuse a build whose references resolve to nothing.
- **Polling to a terminal state** for builds, deployments and knowledge bases, with `timeouts` blocks.
- **Typed blocks** for application settings and data request webhooks; the earlier JSON-string
  attributes `settings_json` and `fields_json` remain as deprecated alternatives, and `webhook_json`
  stays supported for the webhook shapes the typed block does not model.
- `acxd_data_request`: typed `webhook.flow_module` (`module_id`, `alias`, `version`,
  `mock_response`) and `webhook.flow_module_environments` (`production`/`development`, each with
  `module_id`, `alias`, `version`), following the SDK model's FlowModuleConfig and
  FlowModuleEnvironments. A flow-module webhook configured through `webhook_json`
  sends the same request body, so moving to the typed block is a no-op on the wire. Importing a
  flow-module data request still fills `webhook_json`.
- Plan-time checks for flow-module webhooks, through either front door: `alias` and `version`
  together on a `flow_module_environments` entry, `version` below 1, `module_id` outside 1 to 256
  characters, `mock_response` that does not parse as JSON, and a flow-module webhook naming no
  module are errors, since the service rejects each of them. `alias` and `version` together on
  `flow_module` itself only warns: the service accepts it there.
- `acxd_application_build`'s pre-flight, and `data.acxd_application_preflight`, now check
  Generative Journey tools: a `dataRequest` tool invoking a data request that does not exist blocks
  the build. A `knowledgeBase` tool naming a knowledge base by name or by an id not in the workspace,
  and a `flow` tool naming a flow not attached to the application, warn.
- `acxd_flow` warns at plan time when a Generative Journey tool's `timeoutMs` is outside 1 to 30000,
  the SDK model's range.
- `acxd_flow.ai_description` and `acxd_flow.language_codes`. The service accepts both on create and
  on update, and the resource had no argument for either. Both are refreshed on read and filled in by
  `terraform import`; omitted, each keeps the flow's current value. The order of `language_codes` is
  not significant: the same codes in another order plan no change, so an import whose configuration
  lists them in another order than the service still has an empty first plan.
- Examples: a minimal application (`examples/`), a complete 41-resource application (`examples/full/`) and one
  application across four environments from a single configuration (`examples/environments/`).
- `scripts/install.sh`, which builds a release from its tagged source after verifying the source
  against the Go checksum database and the dependencies against the release's `go.sum`. Builds are
  reproducible. No prebuilt binaries are published.
