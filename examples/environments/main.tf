# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# One application, four environments, one configuration.
#
#   terraform apply -var-file=dev.tfvars
#   terraform apply -var-file=prod.tfvars
#
# THE IDEA. Every resource in this provider takes its own `workspace_id`, so an environment is
# selected by a variable rather than by a provider alias. The application's substance — the flow graphs —
# lives in `flows/*.json` and is read with `file()`, so it is byte-identical in every environment:
# what gets promoted is a file, not a copy-paste. The only things that differ are in variables.tf.
#
# WHY NOT PROVIDER ALIASES. The usual Terraform answer to multiple environments is one aliased
# provider block per environment, because most providers scope credentials and target at the
# provider. Here the workspace is per RESOURCE, so aliases would buy nothing and cost a second
# provider configuration to keep in sync. Aliases are still needed to cross REGIONS — `region` is
# provider-level, and there is no per-resource region.
#
# READ THE ALIAS CAVEAT AT THE BOTTOM BEFORE YOU PROMOTE TO PRODUCTION. It is the one thing in this
# workflow that Terraform cannot verify for you, and it is not hypothetical.

terraform {
  # `check` blocks need 1.5. Nothing else here is version-sensitive.
  required_version = ">= 1.11.0" # write-only header values (value_wo)
  required_providers {
    acxd = {
      source = "amazon-connect/acxd"
    }
  }
}

provider "acxd" {
  # region and api_token come from ACXD_REGION and ACXD_SDK_API_TOKEN.
  #
  # `workspace_id` is deliberately NOT set here. Leaving it unset means a resource that forgets its
  # own workspace_id fails loudly instead of quietly landing in whatever ACXD_WORKSPACE_ID happened
  # to be exported — which, in a repository where one config targets production, is the failure mode
  # worth engineering against.
}

# ONE ENCRYPTED BACKEND PER ENVIRONMENT, and this is not optional hygiene.
#
# `terraform.tfstate` holds `webhook_secret` in CLEARTEXT: the provider marks it Sensitive, which
# controls console redaction and not storage. Sharing one state file across environments would also
# mean a single lock and a single blast radius. Uncomment and give each environment its own key:
#
#   terraform {
#     backend "s3" {
#       bucket       = "my-tf-state"
#       key          = "acxd/development/terraform.tfstate"   # <- per environment
#       region       = "ca-central-1"
#       encrypt      = true
#       use_lockfile = true
#     }
#   }
#
# Left commented so this directory still runs with local state for a read-only `terraform plan`.

locals {
  workspace_id = var.workspace_ids[var.environment]

  # The webhook `environments` map takes only `development` and `production`, while the deployment
  # enum has four values. So qa and staging deployments reuse the development webhook entry — stated
  # here rather than hidden, because it is a real asymmetry and not a simplification.
  webhook_env = var.environment == "production" ? "production" : "development"
  webhook_url = var.webhook_urls[var.environment]

  # Prefixing every object with the environment keeps names unambiguous when someone is looking at
  # two workspaces in the console at once.
  name_prefix = "example-${var.environment}"
}

# --- Data request ------------------------------------------------------------
resource "acxd_data_request" "get_policy" {
  workspace_id    = local.workspace_id
  data_request_id = "exampleGetPolicy"
  type            = "object"

  webhook = {
    implementation = "external"
    method         = "POST"
    send_context   = true

    # BOTH keys are set every time. The Test-widget Simulator calls `development`, so an empty
    # development environment makes every call a silent no-op — the kind of failure that looks like
    # a broken application rather than a missing URL. In non-production environments both point at the
    # same non-production backend, which is what `local.webhook_env` resolves.
    environments = {
      development = {
        url     = local.webhook_env == "development" ? local.webhook_url : var.webhook_urls["development"]
        headers = [{ dynamic = false, required = true, key = "x-nlx-shared-secret", value_wo = var.webhook_secret, value_wo_version = 1 }]
      }
      production = {
        url     = local.webhook_env == "production" ? local.webhook_url : var.webhook_urls["development"]
        headers = [{ dynamic = false, required = true, key = "x-nlx-shared-secret", value_wo = var.webhook_secret, value_wo_version = 1 }]
      }
    }
  }

  response_schema = jsonencode({
    type = "object"
    properties = {
      verified = { type = "boolean" }
      profile  = { type = "object", properties = { name = { type = "string" }, customerId = { type = "string" } } }
    }
  })
}

# --- Flow: the artifact that gets promoted -----------------------------------
#
# `file()` rather than a heredoc is the whole point. The bytes on disk are what move from
# development to production, so "the same flow" is a fact about the repository instead of a claim
# about two blocks of JSON someone kept in sync by hand. A diff of flows/ is a complete diff of
# conversational behavior.
#
# `nodes_json` is ForceNew, so editing the file REPLACES the flow. That is why the build below hashes
# it: a replaced flow with no new build leaves the deployed build serving the old graph.
resource "acxd_flow" "authenticate" {
  workspace_id       = local.workspace_id
  flow_id            = "exampleAuthenticateUser"
  description        = "Verify caller identity before account access."
  untrained          = true
  main_language_code = "en-US"

  # Node ids are UUIDs. The service accepts other strings on create and then behaves oddly, so the
  # example that deployed live uses UUIDs and so does this one.
  nodes_json = file("${path.module}/flows/authenticate.json")

  slot_types = [
    { name = "customerId", type = "NLX.AlphaNumeric", sensitive = true },
    # NLX.AlphaNumeric, NOT NLX.Date: on an untrained flow the built-in Date slot does not capture.
    # Take free text and normalize server-side.
    { name = "dob", type = "NLX.AlphaNumeric", sensitive = true },
  ]
}

# --- Knowledge base ----------------------------------------------------------
resource "acxd_knowledge_base" "kb" {
  workspace_id = local.workspace_id
  name         = "${local.name_prefix}-kb"
  type         = "articles"
  description  = "Policy FAQ"

  # Required for publication: a knowledge base with no language is accepted and then fails to
  # publish asynchronously, reporting `status: failed` and no reason.
  main_language_code = "en-US"
  language_codes     = ["en-US"]
}

resource "acxd_knowledge_base_article" "comprehensive" {
  workspace_id      = local.workspace_id
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "What does comprehensive coverage mean?"
  responses         = ["Comprehensive covers damage to your vehicle not caused by a collision — theft, weather, vandalism, and animal strikes."]
  tags              = ["coverage", "auto"]
}

# --- Application -------------------------------------------------------------
resource "acxd_application" "insurance" {
  workspace_id = local.workspace_id
  name         = "${local.name_prefix}-insurance"
  description  = "Insurance claims & policy assistant (${var.environment})"
  flow_ids     = [acxd_flow.authenticate.flow_id]

  # The typed block, not the deprecated `settings_json`. Typing it is what makes `flow_id` and
  # `knowledge_base_id` real dependency edges, so Terraform builds the flow and the knowledge base
  # first. Inside a JSON string they were opaque and the apply ordered itself wrongly.
  settings = {
    language_code  = "en-US"
    language_codes = ["en-US"]
    default_flows = {
      welcome = { flow_id = acxd_flow.authenticate.flow_id }
      unknown = {
        flow_id           = acxd_flow.authenticate.flow_id
        knowledge_base_id = acxd_knowledge_base.kb.id
      }
    }
  }
}

# --- Build -------------------------------------------------------------------
resource "acxd_application_build" "v" {
  workspace_id   = local.workspace_id
  application_id = acxd_application.insurance.id
  version        = var.app_version

  # HASH WHAT THE BUILD ACTUALLY CONTAINS, which includes the flow file. Hashing only `settings`
  # meant editing a flow replaced the flow and cut NO new build, so the deployment kept serving the
  # previous graph while the configuration looked applied and correct.
  content_hash = sha256(jsonencode({
    flow = acxd_flow.authenticate.nodes_json
    app  = acxd_application.insurance.settings
    kb   = acxd_knowledge_base_article.comprehensive.responses
  }))
}

# --- Deployment --------------------------------------------------------------
resource "acxd_application_deployment" "env" {
  workspace_id   = local.workspace_id
  application_id = acxd_application.insurance.id
  build_id       = acxd_application_build.v.build_id
  environment    = var.environment
  language_codes = ["en-US"]

  # A `build_id` change PATCHes this record IN PLACE, which is what preserves the Connect alias
  # binding. Changing `application_id` or `environment` is ForceNew: it deletes the record while the
  # alias keeps routing, which is how an environment ends up serving a build nothing tracks. So
  # promote by changing the build, never by recreating the deployment.
  lifecycle {
    # Cheap insurance against an accidental environment or application edit turning a promotion into
    # a delete-and-recreate. Remove it deliberately when you really are moving the deployment.
    prevent_destroy = false # set true in production once the environment is settled
  }
}

# --- Continuous check: do the application's references still resolve? --------------
#
# The build resource runs these checks only when a build is CUT. Deleting or renaming a context
# variable without touching a flow changes no hash, cuts no build, and silently invalidates the
# deployed application. A `check` block runs on every plan, which is what closes that gap.
#
# Two reasons it is a `check` and not a `precondition`. It reports on the WORLD rather than the
# configuration, so it should warn and not block; and Terraform downgrades everything inside a
# `check` to a warning, including an error from the scoped data source — so a broken or unreachable
# workspace never fails an otherwise-valid plan.
#
# What it does at each stage, measured rather than assumed:
#   from EMPTY state   the application id is not known yet, so the assertion is deferred and
#                      Terraform reports "Check block assertion known after apply". `plan` exits 0.
#   against EXISTING   the data source really reads the workspace (~1 GET per flow plus three
#   infrastructure    listings) and a failed assertion prints as a WARNING, not an error.
# That is why a `plan` with a placeholder token still works in CI.
check "agent_references_resolve" {
  data "acxd_application_preflight" "assistant" {
    workspace_id   = local.workspace_id
    application_id = acxd_application.insurance.id
  }

  assert {
    condition     = data.acxd_application_preflight.assistant.ok
    error_message = "${var.environment}: ${data.acxd_application_preflight.assistant.summary}"
  }
}

# --- Outputs -----------------------------------------------------------------

output "environment" {
  value       = var.environment
  description = "Environment this state manages."
}

output "workspace_id" {
  value       = local.workspace_id
  description = "Workspace this state manages. Verify it before an apply you cannot undo."
}

output "build_id" {
  value       = acxd_application_build.v.build_id
  description = "The build this environment's deployment points at."
}

# THE ONE THING TERRAFORM CANNOT VERIFY, surfaced as an output so it is impossible to miss.
#
# Connect routes traffic by an ALIAS, and the SDK exposes no alias operations — so the provider can
# neither read nor manage the binding that decides which build a caller actually reaches — so a
# deployment record can report a build as `deployed` while the alias still routes callers to an
# older one, and `terraform plan` cannot show drift on it.
#
# So a green apply here means "the deployment record points at this build", NOT "customers are
# hearing this build". Until an alias API exists, confirm in the console after promoting.
output "verify_alias_manually" {
  description = "Manual post-promotion step. Terraform cannot check this."
  value = join(" ", [
    "Deployment record for ${var.environment} points at build ${acxd_application_build.v.build_id}.",
    "Terraform cannot see the Connect ALIAS binding, so confirm in the console that this build is",
    "the one serving traffic before you call the promotion done.",
  ])
}
