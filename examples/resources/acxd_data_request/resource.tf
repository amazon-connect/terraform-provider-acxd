# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The service validates the webhook target when the data request is written, so this has
# to be an endpoint that actually resolves: an unroutable host such as example.invalid
# comes back as 500 "Unable to validate URL target".
variable "policy_webhook_url" {
  description = "HTTPS endpoint ACXD calls for this data request."
  type        = string
}

variable "policy_webhook_secret" {
  description = "Shared secret ACXD sends so the endpoint can authenticate the call."
  type        = string
  sensitive   = true
}

variable "crm_client_secret" {
  description = "OAuth client secret issued by the CRM's authorization server."
  type        = string
  sensitive   = true
}

# An external data request: ACXD POSTs the request payload to your endpoint mid-conversation
# and exposes the response under the flow variable named by data_request_id.
resource "acxd_data_request" "get_policy" {
  data_request_id = "exampleGetPolicy"
  type            = "object"

  # The typed block rather than `webhook_json` (which is for MCP and `provider`
  # webhooks the typed block does not model): it validates
  # implementation/method/environment names at plan time and marks only
  # header values sensitive, so URLs stay readable in plan output. Header values use
  # `value_wo` (Terraform 1.11 or later), so the shared secret is never stored in state;
  # bump value_wo_version to rotate it. On older Terraform, use `value`.
  webhook = {
    implementation = "external"
    method         = "POST"
    # include the conversation's context attributes in the request body
    send_context = true
    url          = var.policy_webhook_url

    # Set BOTH environments. The runtime ignores unrecognized environment names, and the
    # Test-widget Simulator calls `development`, so leaving it empty makes every call a
    # silent no-op with no error anywhere.
    environments = {
      production = {
        url     = var.policy_webhook_url
        headers = [{ key = "x-nlx-shared-secret", value_wo = var.policy_webhook_secret, value_wo_version = 1, dynamic = false, required = true }]
      }
      development = {
        url     = var.policy_webhook_url
        headers = [{ key = "x-nlx-shared-secret", value_wo = var.policy_webhook_secret, value_wo_version = 1, dynamic = false, required = true }]
      }
    }
  }

  request_schema = jsonencode({
    type = "object"
    properties = {
      customerId = { type = "string" }
    }
  })

  # Plain JSON Schema. The console adds a non-standard `isSensitive` keyword to schemas;
  # the provider strips it on write, because the runtime's strict-mode AJV validator
  # throws on an unknown keyword.
  response_schema = jsonencode({
    type = "object"
    properties = {
      verified = { type = "boolean" }
      profile  = { type = "object", properties = { name = { type = "string" }, customerId = { type = "string" } } }
    }
  })
}

# A flow-module data request: ACXD invokes an Amazon Connect flow module instead of calling
# a URL. Attach it to a Generative Journey as a `dataRequest` tool to give the journey the
# module as a tool. The service checks only the shape on save, not that the module exists.
resource "acxd_data_request" "lookup_claim" {
  data_request_id = "exampleLookupClaim"
  type            = "object"

  webhook = {
    implementation = "flow-module"
    flow_module = {
      module_id = "11111111-2222-3333-4444-555555555555" # your Connect flow module id
      alias     = "$LATEST"                              # or `version`; not both
      # Returned instead of invoking the module, e.g. in the Test-widget Simulator.
      mock_response = jsonencode({ status = "open" })
    }
  }

  response_schema = jsonencode({
    type       = "object"
    properties = { status = { type = "string" } }
  })
}

# OAuth 2.0 client credentials. An `oauth` data request is not called itself: it holds the
# settings ACXD uses to fetch an access token for the data requests that name it in
# `oauth_data_request_id`. Keep the client secret in an `acxd_secret` and refer to it as
# `{<name>:NLX.Secret}`; the provider refuses a plaintext secret here.
resource "acxd_secret" "crm_oauth" {
  name     = "exampleCrmOauthSecret"
  value_wo = var.crm_client_secret # write-only: never stored in plan or state
  # Increment to send a new value.
  value_wo_version = 1
}

resource "acxd_data_request" "crm_token" {
  data_request_id = "exampleCrmToken"
  type            = "object"

  webhook = {
    implementation = "oauth"
    oauth = {
      token_endpoint_url = "https://auth.example.com/oauth2/token"
      client_id          = "acxd-insurance-assistant"
      client_secret      = "{${acxd_secret.crm_oauth.name}:NLX.Secret}"
      scopes             = "policies.read"
      client_auth_method = "client_secret_basic"
    }
  }
}

# The data request that calls the API. ACXD sends the access token as its
# `Authorization: Bearer` header; don't set an Authorization header yourself.
resource "acxd_data_request" "policy_details" {
  data_request_id = "examplePolicyDetails"
  type            = "object"

  webhook = {
    implementation        = "external"
    method                = "GET"
    oauth_data_request_id = acxd_data_request.crm_token.data_request_id
    environments = {
      production  = { url = "https://api.example.com/policies" }
      development = { url = "https://api-dev.example.com/policies" }
    }
  }

  response_schema = jsonencode({
    type       = "object"
    properties = { policyNumber = { type = "string" }, status = { type = "string" } }
  })
}
