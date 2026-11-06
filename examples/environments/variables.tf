# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# Everything that differs between environments, and nothing else. If a value is not in this file,
# every environment gets the same one — which is the point of the pattern.

variable "environment" {
  type        = string
  description = "Which deployment environment this apply targets."

  # The SDK's DeploymentEnvironment enum. The provider checks this too, at plan time; checking it
  # here as well means the failure names the tfvars file rather than a resource, which is where the
  # mistake actually is. Note `production`, not `prod` — that one costs people a plan cycle.
  validation {
    condition     = contains(["development", "qa", "staging", "production"], var.environment)
    error_message = "environment must be one of development, qa, staging, production (note: `production`, not `prod`)."
  }
}

variable "workspace_ids" {
  type        = map(string)
  description = <<-EOT
    Workspace id per environment. This is the blast-radius boundary: an apply for `development`
    cannot touch production objects because it never sends production's workspace header.

    A workspace id is an address, not a secret, so these are safe to commit. List the workspaces your
    token can reach with data.acxd_workspaces, or create one with acxd_workspace.
  EOT
}

variable "webhook_urls" {
  type        = map(string)
  description = <<-EOT
    Backend URL per environment, keyed the same way as `workspace_ids`.

    WORTH KNOWING: a data request's webhook `environments` map only takes `development` and
    `production`. A `qa` or `staging` DEPLOYMENT is legal — the enum has four values — but there is
    no matching webhook environment for it, so this example points qa and staging at the
    `development` webhook entry. If you run a real qa backend, that asymmetry is the thing to
    design around.
  EOT
}

variable "webhook_secret" {
  type        = string
  sensitive   = true
  description = <<-EOT
    Shared secret sent as `x-nlx-shared-secret`. Pass it per environment from your secret store —
    NEVER in a committed tfvars file. Terraform writes this to state in CLEARTEXT regardless of
    `sensitive`, which is why each environment needs its own encrypted backend.
  EOT
}

variable "app_version" {
  type        = string
  description = "Version label recorded on the build, e.g. v1.4.0. The same value promotes across environments unchanged."
  default     = "v1.0.0"
}
