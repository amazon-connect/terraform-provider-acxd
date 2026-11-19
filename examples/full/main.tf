# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

# The same insurance application, complete: 41 resources including 10 flows, 6 slot types, 7 data
# requests, a knowledge base with 10 articles, and a build and two deployments.
#
# Every name is prefixed, so this can be applied alongside an existing application without colliding.
# Needs ACXD_REGION, ACXD_SDK_API_TOKEN, ACXD_WORKSPACE_ID and TF_VAR_webhook_shared_secret.
# `terraform plan` reports 41 to add.

terraform {
  required_providers {
    acxd = { source = "amazon-connect/acxd" }
  }
}
provider "acxd" {
  # region = env ACXD_REGION (the region of YOUR Connect instance)
}

variable "webhook_shared_secret" {
  description = "Shared secret sent as the x-nlx-shared-secret header to the data-request webhooks. Set via TF_VAR_webhook_shared_secret; never commit the real value."
  type        = string
  sensitive   = true
}

# --- context variables -------------------------------------------------------
# Flows that reference `{Context.*}` need these to exist, or the application builds successfully and
# then fails to publish.
#
# The typed `type` / `schema_json` attributes, not the deprecated `fields_json`, which goes away at
# v1.0. This example is what people copy, so it shows the form that will still work then.
resource "acxd_context_variable" "tfpExampleCustomerId" {
  name        = "tfpExampleCustomerId"
  type        = "text"
  schema_json = jsonencode({ type = "string" })
}

resource "acxd_context_variable" "tfpExampleCustomerName" {
  name        = "tfpExampleCustomerName"
  type        = "text"
  schema_json = jsonencode({ type = "string" })
}

resource "acxd_context_variable" "tfpExampleGreeted" {
  name        = "tfpExampleGreeted"
  type        = "text"
  schema_json = jsonencode({ type = "string" })
}

resource "acxd_slot_type" "tfpExampleClaimType" {
  slot_type_id = "tfpExampleClaimType"
  values = [
    { value = "Collision", value_id = "tfpExampleClaimType_Collision", synonyms = [] },
    { value = "Theft", value_id = "tfpExampleClaimType_Theft", synonyms = [] },
    { value = "Weather", value_id = "tfpExampleClaimType_Weather", synonyms = [] },
    { value = "Liability", value_id = "tfpExampleClaimType_Liability", synonyms = [] }
  ]
}

resource "acxd_slot_type" "tfpExampleCoverageLevel" {
  slot_type_id = "tfpExampleCoverageLevel"
  values = [
    { value = "Basic", value_id = "tfpExampleCoverageLevel_Basic", synonyms = [] },
    { value = "Standard", value_id = "tfpExampleCoverageLevel_Standard", synonyms = [] },
    { value = "Premium", value_id = "tfpExampleCoverageLevel_Premium", synonyms = [] }
  ]
}

resource "acxd_slot_type" "tfpExamplePolicyType" {
  slot_type_id = "tfpExamplePolicyType"
  values = [
    { value = "Auto", value_id = "tfpExamplePolicyType_Auto", synonyms = [] },
    { value = "Home", value_id = "tfpExamplePolicyType_Home", synonyms = [] },
    { value = "Renters", value_id = "tfpExamplePolicyType_Renters", synonyms = [] }
  ]
}

resource "acxd_slot_type" "tfpExamplePolicySelect" {
  slot_type_id = "tfpExamplePolicySelect"
  values = [
    { value = "POL-001", value_id = "tfpExamplePolicySelect_POL001", synonyms = [] },
    { value = "POL-002", value_id = "tfpExamplePolicySelect_POL002", synonyms = [] }
  ]
}

resource "acxd_slot_type" "tfpExampleYesNo" {
  slot_type_id = "tfpExampleYesNo"
  values = [
    { value = "Yes", value_id = "tfpExampleYesNo_Yes", synonyms = [] },
    { value = "No", value_id = "tfpExampleYesNo_No", synonyms = [] }
  ]
}

resource "acxd_slot_type" "tfpExampleMainIntent" {
  slot_type_id = "tfpExampleMainIntent"
  values = [
    { value = "Policy", value_id = "tfpExampleMainIntent_Policy", synonyms = [] },
    { value = "Claim", value_id = "tfpExampleMainIntent_Claim", synonyms = [] },
    { value = "Billing", value_id = "tfpExampleMainIntent_Billing", synonyms = [] },
    { value = "Quote", value_id = "tfpExampleMainIntent_Quote", synonyms = [] },
    { value = "Agent", value_id = "tfpExampleMainIntent_Agent", synonyms = [] }
  ]
}

resource "acxd_knowledge_base" "kb" {
  name        = "tfpExampleInsuranceKB"
  type        = "articles"
  description = ""
}

resource "acxd_knowledge_base_article" "a0" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "What does collision coverage cover?"
  responses         = ["Damage to your own vehicle from a collision with another vehicle or object, regardless of fault."]
}

resource "acxd_knowledge_base_article" "a1" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "What's a deductible?"
  responses         = ["The amount you pay out of pocket before insurance covers the rest of a covered claim. For example, with a $500 deductible on a $2,000 repair, you pay $500 and we cover $1,500."]
}

resource "acxd_knowledge_base_article" "a2" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "What's the difference between named insured and additional driver?"
  responses         = ["The named insured owns the policy and manages it; additional drivers are covered to drive but don't control the policy."]
}

resource "acxd_knowledge_base_article" "a3" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "How long do I have to file a claim?"
  responses         = ["File as soon as possible; most claims should be reported within 30 days of the incident for smoothest processing."]
}

resource "acxd_knowledge_base_article" "a4" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "Will filing a claim raise my premium?"
  responses         = ["It can, depending on fault, claim type, and history. At-fault and frequent claims are most likely to affect premiums."]
}

resource "acxd_knowledge_base_article" "a5" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "What is liability coverage?"
  responses         = ["Costs you're legally responsible for when you injure someone or damage their property in an at-fault accident."]
}

resource "acxd_knowledge_base_article" "a6" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "How do I lower my premium?"
  responses         = ["Raise your deductible, bundle policies, maintain a clean driving record, or ask about available discounts."]
}

resource "acxd_knowledge_base_article" "a7" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "What does comprehensive coverage cover?"
  responses         = ["Non-collision damage: theft, vandalism, fire, weather, and animal strikes."]
}

resource "acxd_knowledge_base_article" "a8" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "Can I bundle auto and home policies?"
  responses         = ["Yes. Bundling multiple policies typically qualifies for a multi-policy discount."]
}

resource "acxd_knowledge_base_article" "a9" {
  knowledge_base_id = acxd_knowledge_base.kb.id
  question          = "What happens after I file a claim?"
  responses         = ["It's assigned to an adjuster who reviews details, may request documentation or an inspection, then approves and processes payment per your coverage."]
}

resource "acxd_data_request" "tfpExampleGetBilling" {
  data_request_id = "tfpExampleGetBilling"
  type            = "object"
  webhook_json    = <<-EOT
{"method":"POST","environments":{"production":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"},"development":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"}},"sendContext":true,"implementation":"external"}
EOT
  request_schema  = <<-EOT
{"type":"object","properties":{"customerId":{"type":"string"},"policyId":{"type":"string"}}}
EOT
  response_schema = <<-EOT
{"type":"object","properties":{"amountDue":{"type":"number"},"found":{"type":"boolean"},"balance":{"type":"number"},"policyId":{"type":"string"},"dueDate":{"type":"string"},"status":{"type":"string"}}}
EOT
}

resource "acxd_data_request" "tfpExampleGetBillingOverdue" {
  data_request_id = "tfpExampleGetBillingOverdue"
  type            = "object"
  webhook_json    = <<-EOT
{"method":"POST","environments":{"production":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"},"development":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"}},"sendContext":true,"implementation":"external"}
EOT
  request_schema  = <<-EOT
{"type":"object","properties":{"customerId":{"type":"string"},"policyId":{"type":"string"}}}
EOT
  response_schema = <<-EOT
{"type":"object","properties":{"balance":{"type":"number"},"dueDate":{"type":"string"},"status":{"type":"string"}}}
EOT
}

resource "acxd_data_request" "tfpExampleGetClaimStatus" {
  data_request_id = "tfpExampleGetClaimStatus"
  type            = "object"
  webhook_json    = <<-EOT
{"method":"POST","environments":{"production":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"},"development":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"}},"sendContext":true,"implementation":"external"}
EOT
  request_schema  = <<-EOT
{"type":"object","properties":{"customerId":{"type":"string"}}}
EOT
  response_schema = <<-EOT
{"type":"object","properties":{"claims":{"type":"array","items":{"type":"object","properties":{"claimId":{"type":"string"},"submitted":{"type":"string"},"type":{"type":"string"},"status":{"type":"string"}}}},"nextSteps":{"type":"string"},"claimSummary":{"type":"string"},"found":{"type":"boolean"},"status":{"type":"string"}}}
EOT
}

resource "acxd_data_request" "tfpExampleFileClaim" {
  data_request_id = "tfpExampleFileClaim"
  type            = "object"
  webhook_json    = <<-EOT
{"method":"POST","environments":{"production":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"},"development":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"}},"sendContext":true,"implementation":"external"}
EOT
  request_schema  = <<-EOT
{"type":"object","properties":{"customerId":{"type":"string"},"claimType":{"type":"string"},"description":{"type":"string"},"incidentDate":{"type":"string"}}}
EOT
  response_schema = <<-EOT
{"type":"object","properties":{"nextSteps":{"type":"string"},"accepted":{"type":"boolean"},"claimId":{"type":"string"},"status":{"type":"string"}}}
EOT
}

resource "acxd_data_request" "tfpExampleFileClaimReview" {
  data_request_id = "tfpExampleFileClaimReview"
  type            = "object"
  webhook_json    = <<-EOT
{"method":"POST","environments":{"production":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"},"development":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"}},"sendContext":true,"implementation":"external"}
EOT
  request_schema  = <<-EOT
{"type":"object","properties":{"customerId":{"type":"string"},"claimType":{"type":"string"},"description":{"type":"string"},"incidentDate":{"type":"string"}}}
EOT
  response_schema = <<-EOT
{"type":"object","properties":{"nextSteps":{"type":"string"},"accepted":{"type":"boolean"},"claimId":{"type":"string"},"status":{"type":"string"}}}
EOT
}

resource "acxd_data_request" "tfpExampleGetPolicy" {
  data_request_id = "tfpExampleGetPolicy"
  type            = "object"
  webhook_json    = <<-EOT
{"method":"POST","environments":{"production":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"},"development":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"}},"sendContext":true,"implementation":"external"}
EOT
  request_schema  = <<-EOT
{"type":"object","properties":{"customerId":{"type":"string"},"dob":{"type":"string"}}}
EOT
  response_schema = <<-EOT
{"type":"object","properties":{"policies":{"type":"array","items":{"type":"object","properties":{"collision":{"type":"number"},"premium":{"type":"number"},"policyId":{"type":"string"},"liability":{"type":"number"},"deductible":{"type":"number"},"type":{"type":"string"},"comprehensive":{"type":"number"},"status":{"type":"string"}}}},"verified":{"type":"boolean"},"profile":{"type":"object","properties":{"customerId":{"type":"string"},"name":{"type":"string"}}}}}
EOT
}

resource "acxd_data_request" "tfpExampleGetQuote" {
  data_request_id = "tfpExampleGetQuote"
  type            = "object"
  webhook_json    = <<-EOT
{"method":"POST","environments":{"production":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"},"development":{"headers":[{"dynamic":false,"value":"${var.webhook_shared_secret}","key":"x-nlx-shared-secret","required":true}],"url":"https://example.com/webhook/"}},"sendContext":true,"implementation":"external"}
EOT
  request_schema  = <<-EOT
{"type":"object","properties":{"coverageLevel":{"type":"string"},"policyType":{"type":"string"}}}
EOT
  response_schema = <<-EOT
{"type":"object","properties":{"quoteId":{"type":"string"},"coverageLevel":{"type":"string"},"deductible":{"type":"number"},"monthlyPremium":{"type":"number"}}}
EOT
}

resource "acxd_flow" "tfpExampleAuthenticateUser" {
  flow_id            = "tfpExampleAuthenticateUser"
  description        = "exampleAuthenticateUser (ported)"
  untrained          = true
  main_language_code = "en-US"
  slot_types = [
    { name = "customerId", type = "NLX.AlphaNumeric", sensitive = true },
    { name = "dob", type = "NLX.AlphaNumeric", sensitive = true }
  ]
  nodes_json = <<-EOT
{"5e2d6196-2513-4989-8bdb-e53ab0e2ab48":{"metadata":{"stateModifications":[],"split":{}},"modalities":{},"canvasMetadata":{"width":240,"x":800,"y":-300,"isMinimized":false,"height":140},"childNodes":[{"conditions":[{"left":{"name":"tfpExampleGetPolicy.verified","type":"variable"},"operator":"eq","right":{"type":"constant","value":true}}],"nodeId":"a1d54968-85e5-4fe3-97d3-bf97ca5c5ac6"},{"conditions":[],"nodeId":"fb1dcd2a-ee85-474e-ad29-d4ce655d1937"}],"messages":[],"type":"split","nodeId":"5e2d6196-2513-4989-8bdb-e53ab0e2ab48"},"a1d54968-85e5-4fe3-97d3-bf97ca5c5ac6":{"metadata":{"stateModifications":[{"name":"tfpExampleCustomerId","type":"context","modification":"set","value":{"type":"constant","value":"{tfpExampleGetPolicy.profile.customerId:NLX.Variable}"}},{"name":"tfpExampleCustomerName","type":"context","modification":"set","value":{"type":"constant","value":"{tfpExampleGetPolicy.profile.name:NLX.Variable}"}}]},"modalities":{},"canvasMetadata":{"width":240,"x":1100,"y":-400,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"nodeId":"06f17463-1fd0-4aa3-aa11-8d2866f160c5"}],"messages":[{"messageId":"080cd384-3a45-47d1-b140-98bfff2891cb","metadata":{"alternatePhrasings":[]},"body":"You're verified — welcome back, {tfpExampleGetPolicy.profile.name:NLX.Variable}!","type":"text","skipTranslation":false}],"type":"basic","nodeId":"a1d54968-85e5-4fe3-97d3-bf97ca5c5ac6"},"c2072408-f8f3-4263-8695-3d5a502e0200":{"metadata":{"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":-400,"y":-300,"isMinimized":false,"height":133},"childNodes":[{"conditions":[],"nodeId":"9154b12d-a1eb-418d-a617-db27b1129c56"}],"messages":[],"type":"start","nodeId":"c2072408-f8f3-4263-8695-3d5a502e0200"},"5df7f3ca-f446-4b48-a12e-7c25d4e9090c":{"metadata":{"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":500,"y":-300,"isMinimized":false,"height":150},"dataRequests":[{"urlParams":{},"alwaysRetrigger":false,"headers":{},"type":"custom","payload":{"type":"recursive","value":{"customerId":{"type":"constant","value":"{customerId:NLX.AlphaNumeric}"},"dob":{"type":"constant","value":"{dob:NLX.AlphaNumeric}"}}},"variableId":"tfpExampleGetPolicy"}],"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"success"}}],"nodeId":"5e2d6196-2513-4989-8bdb-e53ab0e2ab48"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"in_progress"}}],"nodeId":"5e2d6196-2513-4989-8bdb-e53ab0e2ab48"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"timeout"}}],"nodeId":"fb1dcd2a-ee85-474e-ad29-d4ce655d1937"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"failure"}}],"nodeId":"fb1dcd2a-ee85-474e-ad29-d4ce655d1937"}],"messages":[],"type":"data_request","nodeId":"5df7f3ca-f446-4b48-a12e-7c25d4e9090c"},"b01054ba-34f1-4d1b-a009-3ca6e1f039d1":{"metadata":{"choice":{"associatedSlotIds":[],"showChoices":false,"choiceDisplayFormat":"dropdown","selectedChoiceLabel":"dob","source":"slotType","slotTypeId":"dob"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":200,"y":-300,"isMinimized":false,"height":140},"childNodes":[{"conditions":[{"left":{"name":"dob","type":"slot"},"operator":"exists"}],"nodeId":"5df7f3ca-f446-4b48-a12e-7c25d4e9090c"},{"conditions":[{"left":{"name":"dob","type":"slot"},"operator":"not_exists"}],"nodeId":"b01054ba-34f1-4d1b-a009-3ca6e1f039d1"}],"messages":[{"messageId":"0dc9a496-7fd9-40d2-a24d-bba52b882f0a","metadata":{"alternatePhrasings":[]},"body":"And your date of birth?","type":"text","skipTranslation":false}],"type":"user_choice","nodeId":"b01054ba-34f1-4d1b-a009-3ca6e1f039d1"},"fb1dcd2a-ee85-474e-ad29-d4ce655d1937":{"metadata":{"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":1100,"y":-150,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"nodeId":"63942bb9-06a3-4f47-9f60-e92906fb03e0"}],"messages":[{"messageId":"a29d2771-0ce3-4476-b5ae-1e14dd52b0f9","metadata":{"alternatePhrasings":[]},"body":"Sorry, that didn't match our records.","type":"text","skipTranslation":false}],"type":"basic","nodeId":"fb1dcd2a-ee85-474e-ad29-d4ce655d1937"},"9154b12d-a1eb-418d-a617-db27b1129c56":{"metadata":{"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":-250,"y":-300,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"nodeId":"63942bb9-06a3-4f47-9f60-e92906fb03e0"}],"messages":[{"messageId":"f6e9f4ad-571a-4aa7-9787-e5064573f2a0","metadata":{"alternatePhrasings":[]},"body":"Hi! I can help with your insurance account. First, let's verify your identity.","type":"text","skipTranslation":false}],"type":"basic","nodeId":"9154b12d-a1eb-418d-a617-db27b1129c56"},"06f17463-1fd0-4aa3-aa11-8d2866f160c5":{"metadata":{"redirect":{"intentId":"tfpExampleMainMenu","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":1400,"y":-400,"isMinimized":false,"height":120},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}]}],"messages":[],"type":"redirect","nodeId":"06f17463-1fd0-4aa3-aa11-8d2866f160c5"},"63942bb9-06a3-4f47-9f60-e92906fb03e0":{"metadata":{"choice":{"associatedSlotIds":[],"showChoices":false,"choiceDisplayFormat":"dropdown","selectedChoiceLabel":"customerId","source":"slotType","slotTypeId":"customerId"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":-100,"y":-300,"isMinimized":false,"height":140},"childNodes":[{"conditions":[{"left":{"name":"customerId","type":"slot"},"operator":"exists"}],"nodeId":"b01054ba-34f1-4d1b-a009-3ca6e1f039d1"},{"conditions":[{"left":{"name":"customerId","type":"slot"},"operator":"not_exists"}],"nodeId":"63942bb9-06a3-4f47-9f60-e92906fb03e0"}],"messages":[{"messageId":"e966dbb1-e79f-49cc-80ca-44600352770d","metadata":{"alternatePhrasings":[]},"body":"What's your customer ID?","type":"text","skipTranslation":false}],"type":"user_choice","nodeId":"63942bb9-06a3-4f47-9f60-e92906fb03e0"}}
EOT
}

resource "acxd_flow" "tfpExampleMainMenu" {
  flow_id            = "tfpExampleMainMenu"
  description        = "exampleMainMenu (ported)"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
{"0d951f17-8db2-4e56-ab99-4b8fb89cb748":{"metadata":{"stateModifications":[{"name":"tfpExampleGreeted","type":"context","modification":"set","value":{"type":"constant","value":"true"}}]},"modalities":{},"canvasMetadata":{"x":0,"width":240,"y":-300,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"}],"messages":[{"messageId":"b71bfef8-ae83-413b-88eb-82c170e90f30","metadata":{"alternatePhrasings":[]},"type":"text","body":"Hi! I'm your insurance assistant. How can I help — you can ask about your policy, file a claim, check billing, get a quote, ask an insurance question, or talk to an agent.","skipTranslation":false}],"type":"basic","nodeId":"0d951f17-8db2-4e56-ab99-4b8fb89cb748"},"16c04c05-4e1e-47ac-9ec6-0f843b470c72":{"metadata":{"redirect":{"intentId":"tfpExampleEscalate","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":1080,"width":240,"y":80,"isMinimized":false,"height":111},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"}],"messages":[],"type":"redirect","nodeId":"16c04c05-4e1e-47ac-9ec6-0f843b470c72"},"1de1bdd8-69c0-4a4b-ab59-2e9042832dec":{"metadata":{"redirect":{"intentId":"tfpExampleEndConversation","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":1080,"width":240,"y":170,"isMinimized":false,"height":111},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"}],"messages":[],"type":"redirect","nodeId":"1de1bdd8-69c0-4a4b-ab59-2e9042832dec"},"b7e1c0a2-9d34-4f56-8a1b-1f2e3d4c5b6a":{"metadata":{"stateModifications":[],"split":{}},"modalities":{},"canvasMetadata":{"x":-200,"width":240,"y":-300,"isMinimized":false,"height":140},"childNodes":[{"conditions":[{"left":{"type":"context","name":"tfpExampleGreeted"},"operator":"eq","right":{"type":"constant","value":"true"}}],"nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"},{"conditions":[],"nodeId":"0d951f17-8db2-4e56-ab99-4b8fb89cb748"}],"messages":[],"type":"split","nodeId":"b7e1c0a2-9d34-4f56-8a1b-1f2e3d4c5b6a"},"d5ad2024-98ce-4e63-bb77-88e5dd0f362c":{"metadata":{"redirect":{"intentId":"tfpExampleBillingInquiry","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":1080,"width":240,"y":-190,"isMinimized":false,"height":111},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"}],"messages":[],"type":"redirect","nodeId":"d5ad2024-98ce-4e63-bb77-88e5dd0f362c"},"f9bd18e4-91d9-40f9-a05e-cc1abe129564":{"metadata":{"redirect":{"intentId":"tfpExampleFileClaim","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":1080,"width":240,"y":-370,"isMinimized":false,"height":111},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"}],"messages":[],"type":"redirect","nodeId":"f9bd18e4-91d9-40f9-a05e-cc1abe129564"},"242b97f3-792b-43ab-b4f9-4aaf3701565d":{"metadata":{"redirect":{"intentId":"tfpExampleKnowledgeLookup","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":700,"width":240,"y":-180,"isMinimized":false,"height":111},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"}],"messages":[],"type":"redirect","nodeId":"242b97f3-792b-43ab-b4f9-4aaf3701565d"},"edd0be70-1069-4c92-b2d6-75f78bb8c2c3":{"metadata":{"redirect":{"intentId":"tfpExampleClaimStatus","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":1080,"width":240,"y":-280,"isMinimized":false,"height":111},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"}],"messages":[],"type":"redirect","nodeId":"edd0be70-1069-4c92-b2d6-75f78bb8c2c3"},"2744f2d5-6a23-4ac8-9e25-ea5888483c21":{"metadata":{"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":-393,"width":240,"y":-293,"isMinimized":false,"height":111},"childNodes":[{"conditions":[],"nodeId":"b7e1c0a2-9d34-4f56-8a1b-1f2e3d4c5b6a"}],"messages":[],"type":"start","nodeId":"2744f2d5-6a23-4ac8-9e25-ea5888483c21"},"bf308d6b-9301-4c99-a7b3-c9fa7a49c61a":{"metadata":{"name":"IntentRouter","stateModifications":[],"split":{"modelType":"amazon-nova-2-lite"}},"modalities":{},"canvasMetadata":{"x":700,"width":240,"y":-300,"isMinimized":false,"height":160},"childNodes":[{"generativeCondition":{"prompt":"The user was asked what they would like help with and replied: \"{System.utterance:NLX.System}\". Answer whether the user wants to file, open, start, or submit a NEW insurance claim that has not yet been filed (for example, first-time reporting of an accident, damage, loss, or theft). This does NOT include checking on, updating, or asking about the status of a claim that was already filed, and does NOT include general how-does-it-work questions."},"nodeId":"f9bd18e4-91d9-40f9-a05e-cc1abe129564"},{"generativeCondition":{"prompt":"The user was asked what they would like help with and replied: \"{System.utterance:NLX.System}\". Answer whether the user wants to check the STATUS, progress, or update of a claim they have ALREADY filed."},"nodeId":"edd0be70-1069-4c92-b2d6-75f78bb8c2c3"},{"generativeCondition":{"prompt":"The user was asked what they would like help with and replied: \"{System.utterance:NLX.System}\". Answer whether the user is asking about billing, their bill, a payment they owe, their premium, an amount due on their existing account, or their account balance — NOT the price of a new or additional policy."},"nodeId":"d5ad2024-98ce-4e63-bb77-88e5dd0f362c"},{"generativeCondition":{"prompt":"The user was asked what they would like help with and replied: \"{System.utterance:NLX.System}\". Answer whether the user wants a price quote, estimate, or to buy a new or additional insurance policy."},"nodeId":"873a4297-673f-4358-82d7-07357ce73266"},{"generativeCondition":{"prompt":"The user was asked what they would like help with and replied: \"{System.utterance:NLX.System}\". Answer whether the user wants to review, look up, or ask about the details or coverage of their EXISTING insurance policy."},"nodeId":"23df2836-a04f-4bf7-a4c1-7da87f971a8d"},{"generativeCondition":{"prompt":"The user was asked what they would like help with and replied: \"{System.utterance:NLX.System}\". Answer whether the user wants to speak to a human, a live agent, a representative, or asks to be transferred or escalated."},"nodeId":"16c04c05-4e1e-47ac-9ec6-0f843b470c72"},{"generativeCondition":{"prompt":"The user was asked what they would like help with and replied: \"{System.utterance:NLX.System}\". Answer whether the user wants to end the conversation, says goodbye, or indicates they are finished and need nothing more."},"nodeId":"1de1bdd8-69c0-4a4b-ab59-2e9042832dec"},{"conditions":[],"nodeId":"242b97f3-792b-43ab-b4f9-4aaf3701565d"}],"messages":[],"type":"split","nodeId":"bf308d6b-9301-4c99-a7b3-c9fa7a49c61a"},"f536b22a-962d-4c28-8800-ae20c26e5b6a":{"metadata":{"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":320,"width":240,"y":-300,"isMinimized":false,"height":147},"childNodes":[{"conditions":[],"nodeId":"bf308d6b-9301-4c99-a7b3-c9fa7a49c61a"}],"messages":[{"messageId":"4848f317-8e6e-4ae8-8e0a-0b01babdebb9","metadata":{"alternatePhrasings":[]},"type":"text","body":"What would you like to do?","skipTranslation":false}],"type":"user_input","nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"},"23df2836-a04f-4bf7-a4c1-7da87f971a8d":{"metadata":{"redirect":{"intentId":"tfpExamplePolicyDetails","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":1080,"width":240,"y":-10,"isMinimized":false,"height":111},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"}],"messages":[],"type":"redirect","nodeId":"23df2836-a04f-4bf7-a4c1-7da87f971a8d"},"873a4297-673f-4358-82d7-07357ce73266":{"metadata":{"redirect":{"intentId":"tfpExampleRequestQuote","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":1080,"width":240,"y":-100,"isMinimized":false,"height":111},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"nodeId":"f536b22a-962d-4c28-8800-ae20c26e5b6a"}],"messages":[],"type":"redirect","nodeId":"873a4297-673f-4358-82d7-07357ce73266"}}
EOT
}

resource "acxd_flow" "tfpExampleBillingInquiry" {
  flow_id            = "tfpExampleBillingInquiry"
  description        = ""
  untrained          = true
  main_language_code = "en-US"
  slot_types = [
    { name = "tfpExamplePolicyId", type = "NLX.AlphaNumeric", sensitive = false },
    { name = "tfpExamplePayConfirm", type = "NLX.AlphaNumeric", sensitive = false }
  ]
  nodes_json = <<-EOT
{"7512d0d0-b794-489d-b61e-24baef2f432d":{"metadata":{"redirect":{"intentId":"tfpExampleEscalate","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":350,"y":50,"isMinimized":false,"height":120},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}]}],"messages":[],"type":"redirect","nodeId":"7512d0d0-b794-489d-b61e-24baef2f432d"},"fff1a59e-91c3-4688-b1ae-83bc17431304":{"metadata":{"stateModifications":[],"split":{}},"modalities":{},"canvasMetadata":{"width":240,"x":650,"y":-300,"isMinimized":false,"height":140},"childNodes":[{"conditions":[{"left":{"name":"tfpExampleGetBilling.status","type":"variable"},"operator":"eq","right":{"type":"constant","value":"overdue"}}],"nodeId":"17eb2271-1465-496e-bde4-79d88d88d59b"},{"conditions":[],"nodeId":"ced707d7-d3f4-410a-a992-bfcc86c81ef9"}],"messages":[],"type":"split","nodeId":"fff1a59e-91c3-4688-b1ae-83bc17431304"},"d3ed0a75-e9f2-4dff-9231-70364c3e4751":{"metadata":{"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":350,"y":-180,"isMinimized":false,"height":150},"dataRequests":[{"urlParams":{},"alwaysRetrigger":false,"headers":{},"type":"custom","payload":{"type":"recursive","value":{"customerId":{"type":"constant","value":"{tfpExampleCustomerId:NLX.Context}"},"policyId":{"type":"constant","value":"{tfpExamplePolicyId:NLX.AlphaNumeric}"}}},"variableId":"tfpExampleGetBilling"}],"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"success"}}],"nodeId":"fff1a59e-91c3-4688-b1ae-83bc17431304"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"in_progress"}}],"nodeId":"fff1a59e-91c3-4688-b1ae-83bc17431304"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"timeout"}}],"nodeId":"7512d0d0-b794-489d-b61e-24baef2f432d"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"failure"}}],"nodeId":"7512d0d0-b794-489d-b61e-24baef2f432d"}],"messages":[],"type":"data_request","nodeId":"d3ed0a75-e9f2-4dff-9231-70364c3e4751"},"c1a2b3d4-1111-4a2b-8c3d-0f1e2d3c4b5a":{"metadata":{"choice":{"associatedSlotIds":[],"showChoices":false,"choiceDisplayFormat":"dropdown","selectedChoiceLabel":"tfpExamplePayConfirm","source":"slotType","slotTypeId":"tfpExamplePayConfirm"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":400,"y":200,"isMinimized":false,"height":140},"childNodes":[{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"YES"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"Yes"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"yes"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"YEP"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"Yep"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"yep"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"YEAH"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"Yeah"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"yeah"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"SURE"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"Sure"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"sure"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"PAY"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"Pay"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"pay"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"OK"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"Ok"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"ok"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"okay"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"Okay"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"OKAY"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"Y"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"contains","right":{"type":"constant","value":"y"}}],"nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"exists"}],"nodeId":"2c48a7db-b2dd-41d8-9aec-429232954596"},{"conditions":[{"left":{"name":"tfpExamplePayConfirm","type":"slot"},"operator":"not_exists"}],"nodeId":"c1a2b3d4-1111-4a2b-8c3d-0f1e2d3c4b5a"}],"messages":[{"messageId":"aa11bb22-cc33-4d44-8e55-0f6071829300","metadata":{"alternatePhrasings":[]},"body":"Reply YES to make a payment now, or NO to go back.","type":"text","skipTranslation":false}],"type":"user_choice","nodeId":"c1a2b3d4-1111-4a2b-8c3d-0f1e2d3c4b5a"},"fbd5e1fb-dcc1-4cb3-bc13-02f06750c99d":{"metadata":{"stateModifications":[{"name":"tfpExamplePolicyId","type":"slot","modification":"clear"},{"name":"tfpExamplePayConfirm","type":"slot","modification":"clear"}]},"modalities":{},"canvasMetadata":{"width":240,"x":-393.3333333333333,"y":-293.3333333333333,"isMinimized":false,"height":111},"childNodes":[{"conditions":[],"nodeId":"d3fdae18-38e2-4cd2-bb82-8aaa1a6c494e"}],"messages":[],"type":"start","nodeId":"fbd5e1fb-dcc1-4cb3-bc13-02f06750c99d"},"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b":{"metadata":{"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":700,"y":120,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"nodeId":"2c48a7db-b2dd-41d8-9aec-429232954596"}],"messages":[{"messageId":"aa11bb22-cc33-4d44-8e55-0f6071829301","metadata":{"alternatePhrasings":[]},"body":"Great — I've noted your payment request for $${tfpExampleGetBilling.amountDue:NLX.Variable} on policy {tfpExamplePolicyId:NLX.AlphaNumeric}. You'll receive a confirmation shortly.","type":"text","skipTranslation":false}],"type":"basic","nodeId":"c1a2b3d4-2222-4a2b-8c3d-0f1e2d3c4b5b"},"d3fdae18-38e2-4cd2-bb82-8aaa1a6c494e":{"metadata":{"choice":{"associatedSlotIds":[],"showChoices":false,"choiceDisplayFormat":"dropdown","selectedChoiceLabel":"tfpExamplePolicyId","source":"slotType","slotTypeId":"tfpExamplePolicyId"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":50,"y":-300,"isMinimized":false,"height":140},"childNodes":[{"conditions":[{"left":{"name":"tfpExamplePolicyId","type":"slot"},"operator":"exists"}],"nodeId":"d3ed0a75-e9f2-4dff-9231-70364c3e4751"},{"conditions":[{"left":{"name":"tfpExamplePolicyId","type":"slot"},"operator":"not_exists"}],"nodeId":"d3fdae18-38e2-4cd2-bb82-8aaa1a6c494e"}],"messages":[{"messageId":"8e49d9ca-3b4a-4188-82bd-8f795a6e9d36","metadata":{"alternatePhrasings":[]},"body":"Which policy would you like — please type the policy number (POL-001 or POL-002).","type":"text","skipTranslation":false}],"type":"user_choice","nodeId":"d3fdae18-38e2-4cd2-bb82-8aaa1a6c494e"},"ced707d7-d3f4-410a-a992-bfcc86c81ef9":{"metadata":{"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":900,"y":-420,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"nodeId":"2c48a7db-b2dd-41d8-9aec-429232954596"}],"messages":[{"messageId":"c41b462d-bc3e-4e48-a4eb-f9a9ef0c184e","metadata":{"alternatePhrasings":[]},"body":"Your balance is $${tfpExampleGetBilling.balance:NLX.Variable}, due {tfpExampleGetBilling.dueDate:NLX.Variable} — you're all paid up.","type":"text","skipTranslation":false}],"type":"basic","nodeId":"ced707d7-d3f4-410a-a992-bfcc86c81ef9"},"17eb2271-1465-496e-bde4-79d88d88d59b":{"metadata":{"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":900,"y":-180,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"nodeId":"c1a2b3d4-1111-4a2b-8c3d-0f1e2d3c4b5a"}],"messages":[{"messageId":"f0124fce-c201-41bd-8792-1fd2a966337e","metadata":{"alternatePhrasings":[]},"body":"Your balance is $${tfpExampleGetBilling.balance:NLX.Variable} and it was due {tfpExampleGetBilling.dueDate:NLX.Variable}. Would you like to make a payment?","type":"text","skipTranslation":false}],"type":"basic","nodeId":"17eb2271-1465-496e-bde4-79d88d88d59b"},"2c48a7db-b2dd-41d8-9aec-429232954596":{"metadata":{"redirect":{"intentId":"tfpExampleMainMenu","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":1100,"y":-300,"isMinimized":false,"height":120},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}]}],"messages":[],"type":"redirect","nodeId":"2c48a7db-b2dd-41d8-9aec-429232954596"}}
EOT
}

resource "acxd_flow" "tfpExampleRequestQuote" {
  flow_id            = "tfpExampleRequestQuote"
  description        = ""
  untrained          = true
  main_language_code = "en-US"
  slot_types = [
    { name = "tfpExamplePolicyType", type = "tfpExamplePolicyType", sensitive = false },
    { name = "tfpExampleCoverageLevel", type = "tfpExampleCoverageLevel", sensitive = false }
  ]
  nodes_json = <<-EOT
{"69ce6c33-e037-4938-a60d-804fd6b84c45":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":700,"y":-300,"isMinimized":false,"height":150},"dataRequests":[{"urlParams":{},"alwaysRetrigger":false,"headers":{},"type":"custom","payload":{"type":"recursive","value":{"coverageLevel":{"type":"constant","value":"{tfpExampleCoverageLevel:tfpExampleCoverageLevel}"},"policyType":{"type":"constant","value":"{tfpExamplePolicyType:tfpExamplePolicyType}"}}},"variableId":"tfpExampleGetQuote"}],"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"success"}}],"name":null,"nodeId":"28b4841d-0fd1-4f0b-a0b5-7ebd92767338"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"in_progress"}}],"name":null,"nodeId":"28b4841d-0fd1-4f0b-a0b5-7ebd92767338"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"timeout"}}],"name":null,"nodeId":"5d209fc2-eb51-4caf-82a3-c2698309a6ec"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"failure"}}],"name":null,"nodeId":"5d209fc2-eb51-4caf-82a3-c2698309a6ec"}],"messages":[],"type":"data_request","nodeId":"69ce6c33-e037-4938-a60d-804fd6b84c45"},"0436f46b-a34e-4b7e-bf3a-58c04939c262":{"metadata":{"name":null,"redirect":{"intentId":"tfpExampleMainMenu","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":1200,"y":-300,"isMinimized":false,"height":120},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"name":null}],"messages":[],"type":"redirect","nodeId":"0436f46b-a34e-4b7e-bf3a-58c04939c262"},"411e1084-76cf-425b-9bfa-936fea1b5d68":{"metadata":{"name":null,"stateModifications":[{"name":"tfpExamplePolicyType","type":"slot","modification":"clear"},{"name":"tfpExampleCoverageLevel","type":"slot","modification":"clear"}]},"modalities":{},"canvasMetadata":{"width":240,"x":-393.3333333333333,"y":-293.3333333333333,"isMinimized":false,"height":111},"childNodes":[{"conditions":[],"name":null,"nodeId":"963f1135-4a52-4f86-85b1-47203037cfcf"}],"messages":[],"type":"start","nodeId":"411e1084-76cf-425b-9bfa-936fea1b5d68"},"5d209fc2-eb51-4caf-82a3-c2698309a6ec":{"metadata":{"name":null,"redirect":{"intentId":"tfpExampleEscalate","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":950,"y":-80,"isMinimized":false,"height":120},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"name":null}],"messages":[],"type":"redirect","nodeId":"5d209fc2-eb51-4caf-82a3-c2698309a6ec"},"28b4841d-0fd1-4f0b-a0b5-7ebd92767338":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":950,"y":-300,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"name":null,"nodeId":"0436f46b-a34e-4b7e-bf3a-58c04939c262"}],"messages":[{"messageId":"2903444a-8384-4eac-b7fd-3d9934f131b2","metadata":{"alternatePhrasings":[]},"body":"For a {tfpExamplePolicyType:tfpExamplePolicyType} policy at {tfpExampleCoverageLevel:tfpExampleCoverageLevel} coverage, your estimated premium is $${tfpExampleGetQuote.monthlyPremium:NLX.Variable}/mo with a $${tfpExampleGetQuote.deductible:NLX.Variable} deductible. Quote ref {tfpExampleGetQuote.quoteId:NLX.Variable}.","type":"text","skipTranslation":false}],"type":"basic","nodeId":"28b4841d-0fd1-4f0b-a0b5-7ebd92767338"},"72c82114-a6ac-4712-b9a7-62ba7d6f508f":{"metadata":{"choice":{"idField":null,"showChoices":false,"choiceDisplayFormat":"dropdown","associatedSlotIds":[],"selectedChoiceLabel":"tfpExampleCoverageLevel","labelField":null,"source":"slotType","slotTypeId":"tfpExampleCoverageLevel"},"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":400,"y":-300,"isMinimized":false,"height":140},"childNodes":[{"conditions":[{"left":{"name":"tfpExampleCoverageLevel","type":"slot_value_id"},"operator":"eq","right":{"type":"constant_id","value":"tfpExampleCoverageLevel_Basic"}}],"name":null,"nodeId":"69ce6c33-e037-4938-a60d-804fd6b84c45"},{"conditions":[{"left":{"name":"tfpExampleCoverageLevel","type":"slot_value_id"},"operator":"eq","right":{"type":"constant_id","value":"tfpExampleCoverageLevel_Standard"}}],"name":null,"nodeId":"69ce6c33-e037-4938-a60d-804fd6b84c45"},{"conditions":[{"left":{"name":"tfpExampleCoverageLevel","type":"slot_value_id"},"operator":"eq","right":{"type":"constant_id","value":"tfpExampleCoverageLevel_Premium"}}],"name":null,"nodeId":"69ce6c33-e037-4938-a60d-804fd6b84c45"},{"conditions":[{"left":{"name":"tfpExampleCoverageLevel","type":"slot"},"operator":"not_exists"}],"name":null,"nodeId":"72c82114-a6ac-4712-b9a7-62ba7d6f508f"}],"messages":[{"messageId":"2914b2c2-5df9-41ac-b8a7-a5398073ae34","metadata":{"alternatePhrasings":[]},"body":"What coverage level — Basic, Standard, or Premium?","type":"text","skipTranslation":false}],"type":"user_choice","nodeId":"72c82114-a6ac-4712-b9a7-62ba7d6f508f"},"963f1135-4a52-4f86-85b1-47203037cfcf":{"metadata":{"choice":{"idField":null,"showChoices":false,"choiceDisplayFormat":"dropdown","associatedSlotIds":[],"selectedChoiceLabel":"tfpExamplePolicyType","labelField":null,"source":"slotType","slotTypeId":"tfpExamplePolicyType"},"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":100,"y":-300,"isMinimized":false,"height":140},"childNodes":[{"conditions":[{"left":{"name":"tfpExamplePolicyType","type":"slot_value_id"},"operator":"eq","right":{"type":"constant_id","value":"tfpExamplePolicyType_Auto"}}],"name":null,"nodeId":"72c82114-a6ac-4712-b9a7-62ba7d6f508f"},{"conditions":[{"left":{"name":"tfpExamplePolicyType","type":"slot_value_id"},"operator":"eq","right":{"type":"constant_id","value":"tfpExamplePolicyType_Home"}}],"name":null,"nodeId":"72c82114-a6ac-4712-b9a7-62ba7d6f508f"},{"conditions":[{"left":{"name":"tfpExamplePolicyType","type":"slot_value_id"},"operator":"eq","right":{"type":"constant_id","value":"tfpExamplePolicyType_Renters"}}],"name":null,"nodeId":"72c82114-a6ac-4712-b9a7-62ba7d6f508f"},{"conditions":[{"left":{"name":"tfpExamplePolicyType","type":"slot"},"operator":"not_exists"}],"name":null,"nodeId":"963f1135-4a52-4f86-85b1-47203037cfcf"}],"messages":[{"messageId":"39b15020-dabf-4e48-8b61-020e2f9e2793","metadata":{"alternatePhrasings":[]},"body":"What would you like a quote for — Auto, Home, or Renters?","type":"text","skipTranslation":false}],"type":"user_choice","nodeId":"963f1135-4a52-4f86-85b1-47203037cfcf"}}
EOT
}

resource "acxd_flow" "tfpExampleFileClaim" {
  flow_id            = "tfpExampleFileClaim"
  description        = "exampleFileClaim (ported)"
  untrained          = true
  main_language_code = "en-US"
  slot_types = [
    { name = "claimType", type = "tfpExampleClaimType", sensitive = false },
    { name = "description", type = "NLX.Text", sensitive = false },
    { name = "incidentDate", type = "NLX.Date", sensitive = false }
  ]
  nodes_json = <<-EOT
{"b92ca4a0-eb7c-4145-90ed-efaf15f1457e":{"metadata":{"stateModifications":[],"name":null},"modalities":{},"canvasMetadata":{"x":1150,"width":240,"y":-460,"isMinimized":false,"height":163},"childNodes":[{"name":null,"conditions":[],"nodeId":"39104124-4f21-42c5-8356-efa999d444a4"}],"messages":[{"messageId":"10686fe0-2aeb-4e5f-8352-b6a229774d53","metadata":{"alternatePhrasings":[]},"body":"Filed — claim {tfpExampleFileClaim.claimId:NLX.Variable}. {tfpExampleFileClaim.nextSteps:NLX.Variable}","type":"text","skipTranslation":false}],"type":"basic","nodeId":"b92ca4a0-eb7c-4145-90ed-efaf15f1457e"},"6f3c816d-0e7c-4072-9f4c-f2e968346b30":{"metadata":{"stateModifications":[],"name":null},"modalities":{},"canvasMetadata":{"x":650,"width":240,"y":-460,"isMinimized":false,"height":171},"dataRequests":[{"urlParams":{},"headers":{},"alwaysRetrigger":false,"type":"custom","variableId":"tfpExampleFileClaim","payload":{"type":"recursive","value":{"customerId":{"type":"constant","value":"{tfpExampleCustomerId:NLX.Context}"},"claimType":{"type":"constant","value":"{claimType:tfpExampleClaimType}"},"description":{"type":"constant","value":"{description:NLX.Text}"},"incidentDate":{"type":"constant","value":"{incidentDate:NLX.Date}"},"policyId":{"type":"constant","value":"POL-001"}}}}],"childNodes":[{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"success"}}],"nodeId":"8e3604fa-8364-4afe-ad25-20c6133d1350"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"in_progress"}}],"nodeId":"8e3604fa-8364-4afe-ad25-20c6133d1350"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"timeout"}}],"nodeId":"0e65aa90-d2ef-4e6c-96ca-a18fd508f800"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"failure"}}],"nodeId":"0e65aa90-d2ef-4e6c-96ca-a18fd508f800"}],"messages":[],"type":"data_request","nodeId":"6f3c816d-0e7c-4072-9f4c-f2e968346b30"},"0e65aa90-d2ef-4e6c-96ca-a18fd508f800":{"metadata":{"name":null,"redirect":{"intentId":"tfpExampleEscalate","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":1100,"width":240,"y":-60,"isMinimized":false,"height":111},"childNodes":[{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}]}],"messages":[],"type":"redirect","nodeId":"0e65aa90-d2ef-4e6c-96ca-a18fd508f800"},"3f7448a4-c723-4433-9d0d-1781382de104":{"metadata":{"stateModifications":[],"name":null},"modalities":{},"canvasMetadata":{"x":1150,"width":240,"y":-260,"isMinimized":false,"height":127},"childNodes":[{"name":null,"conditions":[],"nodeId":"39104124-4f21-42c5-8356-efa999d444a4"}],"messages":[{"messageId":"7913b951-fc98-4fd7-8e48-ff1a35ad45d9","metadata":{"alternatePhrasings":[]},"body":"{tfpExampleFileClaim.nextSteps:NLX.Variable}","type":"text","skipTranslation":false}],"type":"basic","nodeId":"3f7448a4-c723-4433-9d0d-1781382de104"},"b40d437a-7002-40e9-9126-6b41876a5ea3":{"metadata":{"name":null,"stateModifications":[],"generativeJourney":{"enableZeroTurnMode":false,"maxTokens":8192,"temperature":0.3,"exitConditions":[],"maxSteps":10,"dataCapture":{"data":[{"type":"slot","name":"claimType","required":true},{"type":"slot","name":"description","required":true},{"type":"slot","name":"incidentDate","required":true}],"exitEnabled":true},"modelType":"amazon-nova-2-lite","prompt":"You help a customer file an insurance claim. Collect three things: the claim type (collision, theft, weather, or liability), a short description of what happened, and the incident date. Ask naturally, one item at a time, and accept details given out of order. Once you have all three, summarize them back and ask the customer to confirm. Only after they explicitly confirm should the claim proceed — the system will file it and return the official claim number. Never invent or state a claim number yourself.","tools":[]}},"modalities":{},"canvasMetadata":{"x":100,"width":240,"y":-300,"isMinimized":false,"height":251},"childNodes":[{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"data_captured"}}],"nodeId":"da5abb90-927c-4567-826d-fafc1d7339ce"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"timeout"}}],"nodeId":"0e65aa90-d2ef-4e6c-96ca-a18fd508f800"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"failure"}}],"nodeId":"0e65aa90-d2ef-4e6c-96ca-a18fd508f800"}],"messages":[],"type":"generative_journey","nodeId":"b40d437a-7002-40e9-9126-6b41876a5ea3"},"39104124-4f21-42c5-8356-efa999d444a4":{"metadata":{"name":null,"redirect":{"intentId":"tfpExampleMainMenu","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":1400,"width":240,"y":-300,"isMinimized":false,"height":111},"childNodes":[{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}]}],"messages":[],"type":"redirect","nodeId":"39104124-4f21-42c5-8356-efa999d444a4"},"64b52dc7-467f-4e87-af6a-c882603ec385":{"metadata":{"stateModifications":[],"name":null},"modalities":{},"canvasMetadata":{"x":650,"width":240,"y":-200,"isMinimized":false,"height":171},"dataRequests":[{"urlParams":{},"headers":{},"alwaysRetrigger":false,"type":"custom","variableId":"tfpExampleFileClaimReview","payload":{"type":"recursive","value":{"customerId":{"type":"constant","value":"{tfpExampleCustomerId:NLX.Context}"},"claimType":{"type":"constant","value":"{claimType:tfpExampleClaimType}"},"description":{"type":"constant","value":"{description:NLX.Text}"},"incidentDate":{"type":"constant","value":"{incidentDate:NLX.Date}"},"policyId":{"type":"constant","value":"POL-001"}}}}],"childNodes":[{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"success"}}],"nodeId":"3f7448a4-c723-4433-9d0d-1781382de104"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"in_progress"}}],"nodeId":"3f7448a4-c723-4433-9d0d-1781382de104"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"timeout"}}],"nodeId":"0e65aa90-d2ef-4e6c-96ca-a18fd508f800"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"failure"}}],"nodeId":"0e65aa90-d2ef-4e6c-96ca-a18fd508f800"}],"messages":[],"type":"data_request","nodeId":"64b52dc7-467f-4e87-af6a-c882603ec385"},"588c1f72-3867-4ce1-97c6-049ff703405c":{"metadata":{"stateModifications":[],"name":null},"modalities":{},"canvasMetadata":{"x":-393.3333333333333,"width":240,"y":-293.3333333333333,"isMinimized":false,"height":111},"childNodes":[{"name":null,"conditions":[],"nodeId":"b40d437a-7002-40e9-9126-6b41876a5ea3"}],"messages":[],"type":"start","nodeId":"588c1f72-3867-4ce1-97c6-049ff703405c"},"8e3604fa-8364-4afe-ad25-20c6133d1350":{"metadata":{"name":null,"stateModifications":[],"split":{"modelName":null}},"modalities":{},"canvasMetadata":{"x":900,"width":240,"y":-360,"isMinimized":false,"height":127},"childNodes":[{"name":null,"conditions":[{"left":{"type":"variable","name":"tfpExampleFileClaim.accepted"},"operator":"eq","right":{"type":"constant","value":true}}],"nodeId":"b92ca4a0-eb7c-4145-90ed-efaf15f1457e"},{"name":null,"conditions":[],"nodeId":"3f7448a4-c723-4433-9d0d-1781382de104"}],"messages":[],"type":"split","nodeId":"8e3604fa-8364-4afe-ad25-20c6133d1350"},"da5abb90-927c-4567-826d-fafc1d7339ce":{"metadata":{"name":null,"stateModifications":[],"split":{"modelName":null}},"modalities":{},"canvasMetadata":{"x":400,"width":240,"y":-300,"isMinimized":false,"height":127},"childNodes":[{"name":null,"conditions":[{"left":{"type":"slot_value_id","name":"claimType"},"operator":"eq","right":{"type":"constant_id","value":"tfpExampleClaimType_Liability"}}],"nodeId":"64b52dc7-467f-4e87-af6a-c882603ec385"},{"name":null,"conditions":[],"nodeId":"6f3c816d-0e7c-4072-9f4c-f2e968346b30"}],"messages":[],"type":"split","nodeId":"da5abb90-927c-4567-826d-fafc1d7339ce"}}
EOT
}

resource "acxd_flow" "tfpExampleClaimStatus" {
  flow_id            = "tfpExampleClaimStatus"
  description        = "exampleClaimStatus (ported)"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
{"05841a94-322f-41f7-b6c7-b872df3a3387":{"metadata":{"name":null,"redirect":{"intentId":"tfpExampleMainMenu","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":1400,"y":-420,"isMinimized":false,"height":120},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"name":null}],"messages":[],"type":"redirect","nodeId":"05841a94-322f-41f7-b6c7-b872df3a3387"},"ce41ce3d-9cec-465d-8879-f7059ddaf40f":{"metadata":{"name":null,"stateModifications":[],"split":{"modelName":null}},"modalities":{},"canvasMetadata":{"width":240,"x":700,"y":-300,"isMinimized":false,"height":140},"childNodes":[{"conditions":[{"left":{"name":"tfpExampleGetClaimStatus.found","type":"variable"},"operator":"eq","right":{"type":"constant","value":true}}],"name":null,"nodeId":"b2f64a95-8cfa-4587-b58d-db7ef2361bd1"},{"conditions":[],"name":null,"nodeId":"898f36b9-60fa-46bf-845a-00cae69cae8f"}],"messages":[],"type":"split","nodeId":"ce41ce3d-9cec-465d-8879-f7059ddaf40f"},"b57de2f4-ea2d-4be6-8a4e-ae054b8b46be":{"metadata":{"name":null,"redirect":{"intentId":"tfpExampleMainMenu","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":1400,"y":-180,"isMinimized":false,"height":120},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"name":null}],"messages":[],"type":"redirect","nodeId":"b57de2f4-ea2d-4be6-8a4e-ae054b8b46be"},"4739ca34-c795-403c-b18b-4064f5b11a9f":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":350,"y":-300,"isMinimized":false,"height":120},"dataRequests":[{"urlParams":{},"alwaysRetrigger":true,"headers":{},"type":"custom","payload":{"type":"recursive","value":{"customerId":{"type":"constant","value":"{tfpExampleCustomerId:NLX.Context}"}}},"variableId":"tfpExampleGetClaimStatus"}],"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"success"}}],"name":null,"nodeId":"ce41ce3d-9cec-465d-8879-f7059ddaf40f"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"in_progress"}}],"name":null,"nodeId":"ce41ce3d-9cec-465d-8879-f7059ddaf40f"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"timeout"}}],"name":null,"nodeId":"898f36b9-60fa-46bf-845a-00cae69cae8f"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"failure"}}],"name":null,"nodeId":"898f36b9-60fa-46bf-845a-00cae69cae8f"}],"messages":[],"type":"data_request","nodeId":"4739ca34-c795-403c-b18b-4064f5b11a9f"},"898f36b9-60fa-46bf-845a-00cae69cae8f":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":1050,"y":-180,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"name":null,"nodeId":"b57de2f4-ea2d-4be6-8a4e-ae054b8b46be"}],"messages":[{"messageId":"6141d071-d824-44ac-a0dd-9568ab3ec1c8","metadata":{"alternatePhrasings":[]},"body":"I couldn't find any open claims on your account. If you'd like to file one, just say \"file a claim\".","type":"text","skipTranslation":false}],"type":"basic","nodeId":"898f36b9-60fa-46bf-845a-00cae69cae8f"},"b2f64a95-8cfa-4587-b58d-db7ef2361bd1":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":1050,"y":-420,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"name":null,"nodeId":"05841a94-322f-41f7-b6c7-b872df3a3387"}],"messages":[{"messageId":"fcf567b6-cfeb-4bdf-8074-1888e0c304e5","metadata":{"alternatePhrasings":[]},"body":"Your {tfpExampleGetClaimStatus.claimSummary:NLX.Variable}. {tfpExampleGetClaimStatus.nextSteps:NLX.Variable}","type":"text","skipTranslation":false}],"type":"basic","nodeId":"b2f64a95-8cfa-4587-b58d-db7ef2361bd1"},"35afe1f6-8f5b-46fd-9ed7-8e7b9142d545":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":-400,"y":-300,"isMinimized":false,"height":111},"childNodes":[{"conditions":[],"name":null,"nodeId":"4739ca34-c795-403c-b18b-4064f5b11a9f"}],"messages":[],"type":"start","nodeId":"35afe1f6-8f5b-46fd-9ed7-8e7b9142d545"}}
EOT
}

resource "acxd_flow" "tfpExamplePolicyDetails" {
  flow_id            = "tfpExamplePolicyDetails"
  description        = "examplePolicyDetails (ported)"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
{"3e183c66-b68c-4ad5-88f3-8f391c5d9f97":{"metadata":{"name":null,"redirect":{"intentId":"tfpExampleEscalate","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":300,"y":-100,"isMinimized":false,"height":111},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"name":null}],"messages":[],"type":"redirect","nodeId":"3e183c66-b68c-4ad5-88f3-8f391c5d9f97"},"dfd66403-5fd5-4156-b8ce-4c78b6e8f8a8":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":300,"y":-300,"isMinimized":false,"height":181},"childNodes":[{"conditions":[],"name":null,"nodeId":"b66f4571-a925-4c6b-86a2-aed62bde2462"}],"messages":[{"messageId":"ed611790-239b-4dc1-a9d3-a71c66f9a628","metadata":{"alternatePhrasings":[]},"body":"Here are your policies: {tfpExampleGetPolicy.policies:NLX.Variable}. Your Auto policy POL-001 is active at $125/mo with a $500 deductible.","type":"text","skipTranslation":false}],"type":"basic","nodeId":"dfd66403-5fd5-4156-b8ce-4c78b6e8f8a8"},"5e75c8b9-98e2-42e3-aa04-4348391976e4":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":-393.3333333333333,"y":-293.3333333333333,"isMinimized":false,"height":111},"childNodes":[{"conditions":[],"name":null,"nodeId":"8e019cce-27ce-4cbf-966b-e712fe52e4fe"}],"messages":[],"type":"start","nodeId":"5e75c8b9-98e2-42e3-aa04-4348391976e4"},"b66f4571-a925-4c6b-86a2-aed62bde2462":{"metadata":{"name":null,"redirect":{"intentId":"tfpExampleMainMenu","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":650,"y":-300,"isMinimized":false,"height":111},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"name":null}],"messages":[],"type":"redirect","nodeId":"b66f4571-a925-4c6b-86a2-aed62bde2462"},"8e019cce-27ce-4cbf-966b-e712fe52e4fe":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":0,"y":-300,"isMinimized":false,"height":171},"dataRequests":[{"urlParams":{},"alwaysRetrigger":false,"headers":{},"type":"custom","payload":{"type":"recursive","value":{"customerId":{"type":"constant","value":"{tfpExampleCustomerId:NLX.Context}"}}},"variableId":"tfpExampleGetPolicy"}],"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"success"}}],"name":null,"nodeId":"dfd66403-5fd5-4156-b8ce-4c78b6e8f8a8"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"in_progress"}}],"name":null,"nodeId":"dfd66403-5fd5-4156-b8ce-4c78b6e8f8a8"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"timeout"}}],"name":null,"nodeId":"3e183c66-b68c-4ad5-88f3-8f391c5d9f97"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"failure"}}],"name":null,"nodeId":"3e183c66-b68c-4ad5-88f3-8f391c5d9f97"}],"messages":[],"type":"data_request","nodeId":"8e019cce-27ce-4cbf-966b-e712fe52e4fe"}}
EOT
}

resource "acxd_flow" "tfpExampleKnowledgeLookup" {
  flow_id            = "tfpExampleKnowledgeLookup"
  description        = "exampleKnowledgeLookup (ported)"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
{"ff84efcc-bb72-4a92-9dca-f6350f80433b":{"metadata":{"stateModifications":[],"name":null},"modalities":{},"canvasMetadata":{"x":600,"width":240,"y":-420,"isMinimized":false,"height":127},"childNodes":[{"name":null,"conditions":[],"nodeId":"c2ff1340-257f-44ae-abc5-42600ab2df9d"}],"messages":[{"messageId":"e98e414f-b9c1-4003-889d-effb496c02b6","metadata":{"alternatePhrasings":[]},"body":"{kb.answer:NLX.Local}","type":"text","skipTranslation":false}],"type":"basic","nodeId":"ff84efcc-bb72-4a92-9dca-f6350f80433b"},"4dbbddd7-5fa3-4a5d-9b6b-6ac1e9130313":{"metadata":{"name":null,"redirect":{"intentId":"tfpExampleEscalate","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":900,"width":240,"y":-120,"isMinimized":false,"height":111},"childNodes":[{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}]}],"messages":[],"type":"redirect","nodeId":"4dbbddd7-5fa3-4a5d-9b6b-6ac1e9130313"},"29d46a30-8aa9-4f73-9245-5577fbb63971":{"metadata":{"name":null,"stateModifications":[],"knowledgeBase":{"name":"kb","knowledgeBaseId":"${acxd_knowledge_base.kb.id}","filters":{"items":[],"operator":"or"},"question":"{System.utterance:NLX.System}","includeCitation":false,"prompt":null}},"modalities":{},"canvasMetadata":{"x":300,"width":240,"y":-300,"isMinimized":false,"height":219},"childNodes":[{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"match"}}],"nodeId":"ff84efcc-bb72-4a92-9dca-f6350f80433b"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"no_match"}}],"nodeId":"d794d4ed-a957-459e-aece-e1b990d08af0"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"timeout"}}],"nodeId":"4dbbddd7-5fa3-4a5d-9b6b-6ac1e9130313"},{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"failure"}}],"nodeId":"4dbbddd7-5fa3-4a5d-9b6b-6ac1e9130313"}],"messages":[],"type":"knowledge_base","nodeId":"29d46a30-8aa9-4f73-9245-5577fbb63971"},"80af5f22-1b5f-4a2d-a180-b3ce5837d1a0":{"metadata":{"stateModifications":[],"name":null},"modalities":{},"canvasMetadata":{"x":-393.3333333333333,"width":240,"y":-293.3333333333333,"isMinimized":false,"height":224},"childNodes":[{"name":null,"conditions":[],"nodeId":"29d46a30-8aa9-4f73-9245-5577fbb63971"}],"messages":[],"type":"start","nodeId":"80af5f22-1b5f-4a2d-a180-b3ce5837d1a0"},"c2ff1340-257f-44ae-abc5-42600ab2df9d":{"metadata":{"name":null,"redirect":{"intentId":"tfpExampleMainMenu","type":"flow"},"stateModifications":[]},"modalities":{},"canvasMetadata":{"x":900,"width":240,"y":-300,"isMinimized":false,"height":111},"childNodes":[{"name":null,"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}]}],"messages":[],"type":"redirect","nodeId":"c2ff1340-257f-44ae-abc5-42600ab2df9d"},"d794d4ed-a957-459e-aece-e1b990d08af0":{"metadata":{"stateModifications":[],"name":null},"modalities":{},"canvasMetadata":{"x":600,"width":240,"y":-180,"isMinimized":false,"height":163},"childNodes":[{"name":null,"conditions":[],"nodeId":"4dbbddd7-5fa3-4a5d-9b6b-6ac1e9130313"}],"messages":[{"messageId":"505e5341-08c5-4ba4-bee2-6f6b96cd4400","metadata":{"alternatePhrasings":[]},"body":"I don't have that in my knowledge base — want me to connect you to an agent?","type":"text","skipTranslation":false}],"type":"basic","nodeId":"d794d4ed-a957-459e-aece-e1b990d08af0"}}
EOT
}

resource "acxd_flow" "tfpExampleEscalate" {
  flow_id            = "tfpExampleEscalate"
  description        = "exampleEscalate (ported)"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
{"c95c09f6-287d-45ed-8274-536746ce406a":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":-100,"y":-300,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"name":null,"nodeId":"f2a20ad1-69e9-43fe-b027-d381baf6bd78"}],"messages":[{"messageId":"5412281c-bc49-45d5-9cda-78110919efe9","metadata":{"alternatePhrasings":[]},"body":"Let me connect you with a specialist who can help.","type":"text","skipTranslation":false}],"type":"basic","nodeId":"c95c09f6-287d-45ed-8274-536746ce406a"},"745b5841-62aa-4633-a20b-87d9849189ab":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":500,"y":-300,"isMinimized":false,"height":120},"childNodes":[{"conditions":[],"name":null}],"messages":[{"messageId":"d3a5c341-8bfe-4e5f-9a7c-e159116769b4","metadata":{"alternatePhrasings":[]},"body":"If we get disconnected, please call us back at 1-800-555-0100. Goodbye!","type":"text","skipTranslation":false}],"type":"basic","nodeId":"745b5841-62aa-4633-a20b-87d9849189ab"},"f2a20ad1-69e9-43fe-b027-d381baf6bd78":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":200,"y":-300,"isMinimized":false,"height":120},"childNodes":[{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"timeout"}}],"name":null,"nodeId":"745b5841-62aa-4633-a20b-87d9849189ab"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"failure"}}],"name":null,"nodeId":"745b5841-62aa-4633-a20b-87d9849189ab"},{"conditions":[{"left":{"type":"node_status"},"operator":"eq","right":{"type":"constant","value":"continuation"}}],"name":null,"nodeId":"745b5841-62aa-4633-a20b-87d9849189ab"}],"messages":[],"type":"escalate","nodeId":"f2a20ad1-69e9-43fe-b027-d381baf6bd78"},"55b98ed6-cd97-4006-a56a-8b955dd27577":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":-393.3333333333333,"y":-293.3333333333333,"isMinimized":false,"height":111},"childNodes":[{"conditions":[],"name":null,"nodeId":"c95c09f6-287d-45ed-8274-536746ce406a"}],"messages":[],"type":"start","nodeId":"55b98ed6-cd97-4006-a56a-8b955dd27577"}}
EOT
}

resource "acxd_flow" "tfpExampleEndConversation" {
  flow_id            = "tfpExampleEndConversation"
  description        = "exampleEndConversation (ported)"
  untrained          = true
  main_language_code = "en-US"
  nodes_json         = <<-EOT
{"a1b27f41-fccb-4797-a34a-ae25bacabd77":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":400,"y":-300,"isMinimized":false,"height":120},"childNodes":[],"messages":[{"messageId":"37ba6b85-9261-44bf-9be5-8bb4c894cd63","metadata":{"alternatePhrasings":[]},"body":"You're all set, {tfpExampleCustomerName:NLX.Context} — thanks for calling, and take care!","type":"text","skipTranslation":false}],"type":"basic","nodeId":"a1b27f41-fccb-4797-a34a-ae25bacabd77"},"0377b08d-8640-43d9-964b-1a654fce180f":{"metadata":{"name":null,"stateModifications":[]},"modalities":{},"canvasMetadata":{"width":240,"x":-400,"y":-300,"isMinimized":false,"height":133},"childNodes":[{"conditions":[],"name":null,"nodeId":"a1b27f41-fccb-4797-a34a-ae25bacabd77"}],"messages":[],"type":"start","nodeId":"0377b08d-8640-43d9-964b-1a654fce180f"}}
EOT
}

resource "acxd_application" "insurance" {
  name        = "example-insurance-tf-e2e"
  description = "Insurance Claims & Policy assistant (Terraform-managed, complete parity)."
  flow_ids    = [acxd_flow.tfpExampleAuthenticateUser.flow_id, acxd_flow.tfpExampleMainMenu.flow_id, acxd_flow.tfpExampleBillingInquiry.flow_id, acxd_flow.tfpExampleRequestQuote.flow_id, acxd_flow.tfpExampleFileClaim.flow_id, acxd_flow.tfpExampleClaimStatus.flow_id, acxd_flow.tfpExamplePolicyDetails.flow_id, acxd_flow.tfpExampleKnowledgeLookup.flow_id, acxd_flow.tfpExampleEscalate.flow_id, acxd_flow.tfpExampleEndConversation.flow_id]
  # FULL live settings (incl. languageSettings — required by the I18N build workflow)
  settings_json = <<-EOT
{
  "languageCodes": [
    "en-US"
  ],
  "thresholds": {
    "incomprehensionCount": 2
  },
  "repeatOnIncomprehension": false,
  "conversationTTL": 5,
  "languageSettings": [
    {
      "languageCode": "en-US",
      "useNativeLanguage": true,
      "region": "global"
    }
  ],
  "languageCode": "en-US",
  "clusters": {
    "phraseThreshold": {
      "count": 100
    },
    "enabled": false,
    "retention": {
      "count": 30,
      "resolution": "DAY"
    },
    "frequency": {
      "count": 1,
      "resolution": "MONTH"
    }
  },
  "defaultFlows": {
    "ACXD.Fallback": {
      "flowId": "tfpExampleEscalate"
    },
    "ACXD.Unknown": {
      "flowId": "tfpExampleKnowledgeLookup",
      "knowledgeBaseId": "${acxd_knowledge_base.kb.id}"
    },
    "ACXD.Welcome": {
      "flowId": "tfpExampleAuthenticateUser"
    }
  }
}
EOT
  # context attributes, data requests, and the KB must exist before the app build validates references
  depends_on = [acxd_context_variable.tfpExampleCustomerId, acxd_context_variable.tfpExampleCustomerName, acxd_context_variable.tfpExampleGreeted, acxd_data_request.tfpExampleGetBilling, acxd_data_request.tfpExampleGetBillingOverdue, acxd_data_request.tfpExampleGetClaimStatus, acxd_data_request.tfpExampleFileClaim, acxd_data_request.tfpExampleFileClaimReview, acxd_data_request.tfpExampleGetPolicy, acxd_data_request.tfpExampleGetQuote, acxd_knowledge_base.kb]
}

resource "acxd_application_build" "v" {
  application_id = acxd_application.insurance.id
  version        = "v1.3.0"
  # Hash the FLOWS as well as the settings. Hashing settings alone meant editing any of the
  # ten flows replaced the flow but cut no new build, so the deployment kept serving the old
  # one — the same silent staleness as the alias blind spot, except self-inflicted.
  content_hash = sha256(jsonencode({
    settings = acxd_application.insurance.settings_json
    flows = [for f in [
      acxd_flow.tfpExampleMainMenu, acxd_flow.tfpExampleAuthenticateUser,
      acxd_flow.tfpExamplePolicyDetails, acxd_flow.tfpExampleClaimStatus,
      acxd_flow.tfpExampleFileClaim, acxd_flow.tfpExampleBillingInquiry,
      acxd_flow.tfpExampleRequestQuote, acxd_flow.tfpExampleKnowledgeLookup,
      acxd_flow.tfpExampleEscalate, acxd_flow.tfpExampleEndConversation,
    ] : f.nodes_json]
  }))
}

resource "acxd_application_deployment" "dev" {
  application_id = acxd_application.insurance.id
  build_id       = acxd_application_build.v.build_id
  environment    = "development"
}

resource "acxd_application_deployment" "prod" {
  application_id = acxd_application.insurance.id
  build_id       = acxd_application_build.v.build_id
  environment    = "production"
}

output "application_id" { value = acxd_application.insurance.id }
output "deployment_status" { value = acxd_application_deployment.prod.status }
