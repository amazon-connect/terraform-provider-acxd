// Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// Contract tests for flow-module support: the typed `flow_module` / `flow_module_environments`
// attributes, the plan-time rules both front doors share, the Generative Journey tool checks in the
// build pre-flight, and the tool `timeoutMs` range.
//
// The wire shapes are the SDK model's (FlowModuleConfig, FlowModuleEnvironment and
// GenerativeJourneyTool in the ACXD SDK model). `flowModule` and `flowModuleEnvironments` are
// live-verified by TestAccDataRequest_flowModuleTyped, and the `dataRequest` tool shape by the captured
// agent in testdata/preflight/journey_tools_agent.json. The `flow` and `knowledgeBase` tool shapes are
// still model-only.

// flowModuleJSON is a flow-module webhook in the SDK's own spelling, the form a `webhook_json`
// config writes.
const flowModuleJSON = `{"implementation":"flow-module","sendContext":true,` +
	`"flowModule":{"moduleId":"mod-1","alias":"$LATEST","mockResponse":"{\"ok\":true}"},` +
	`"flowModuleEnvironments":{"production":{"moduleId":"mod-1","version":3},"development":{"alias":"$LATEST"}}}`

// flowModuleTyped is flowModuleJSON as the typed block.
func flowModuleTyped() *webhookModel {
	return &webhookModel{
		Implementation: types.StringValue("flow-module"),
		SendContext:    types.BoolValue(true),
		FlowModule: &webhookFlowModuleModel{
			ModuleID:     types.StringValue("mod-1"),
			Alias:        types.StringValue("$LATEST"),
			Version:      types.Int64Null(),
			MockResponse: types.StringValue(`{"ok":true}`),
		},
		FlowModuleEnvironments: map[string]webhookFlowModuleEnvModel{
			"production":  {ModuleID: types.StringValue("mod-1"), Alias: types.StringNull(), Version: types.Int64Value(3)},
			"development": {ModuleID: types.StringNull(), Alias: types.StringValue("$LATEST"), Version: types.Int64Null()},
		},
	}
}

// The typed block must be an equivalent front door: a config moved from `webhook_json` to
// `flow_module` sends the same bytes, so the move is a no-op on the wire.
func TestFlowModule_TypedAndJSONAreByteIdentical(t *testing.T) {
	fromJSON, err := buildWebhookBody(nil, types.StringValue(flowModuleJSON))
	if err != nil {
		t.Fatalf("json front door: %v", err)
	}
	fromTyped, err := buildWebhookBody(flowModuleTyped(), types.StringNull())
	if err != nil {
		t.Fatalf("typed front door: %v", err)
	}
	gotJSON, gotTyped := canonical(t, fromJSON), canonical(t, fromTyped)
	if gotJSON != gotTyped {
		t.Errorf("the two front doors must produce identical bodies\n json: %s\n typed: %s", gotJSON, gotTyped)
	}
	// `version` must reach the wire as a NUMBER, and mockResponse as a STRING.
	for _, want := range []string{`"version":3`, `"mockResponse":"{\"ok\":true}"`, `"moduleId":"mod-1"`} {
		if !strings.Contains(gotTyped, want) {
			t.Errorf("typed body is missing %s: %s", want, gotTyped)
		}
	}
}

func TestFlowModule_ToAPIOmitsUnsetFields(t *testing.T) {
	w := &webhookModel{
		Implementation: types.StringValue("flow-module"),
		FlowModule: &webhookFlowModuleModel{
			ModuleID:     types.StringValue("mod-1"),
			Alias:        types.StringNull(),
			Version:      types.Int64Null(),
			MockResponse: types.StringNull(),
		},
	}
	body, err := w.toAPI()
	if err != nil {
		t.Fatal(err)
	}
	if got := canonical(t, body["flowModule"]); got != `{"moduleId":"mod-1"}` {
		t.Errorf("unset alias/version/mockResponse must be omitted, got %s", got)
	}
	if _, ok := body["flowModuleEnvironments"]; ok {
		t.Error("flowModuleEnvironments must be omitted when not configured")
	}
}

func TestFlowModule_SchemaShape(t *testing.T) {
	wh := dataRequestWebhookAttr(t).(schema.SingleNestedAttribute)
	fm, ok := wh.Attributes["flow_module"].(schema.SingleNestedAttribute)
	if !ok {
		t.Fatalf("webhook.flow_module must be a single nested attribute, got %T", wh.Attributes["flow_module"])
	}
	if !fm.IsOptional() {
		t.Error("flow_module must be Optional, or every external webhook would need one")
	}
	if !fm.Attributes["module_id"].IsRequired() {
		t.Error("flow_module.module_id must be Required, as FlowModuleConfig.moduleId is")
	}
	if _, ok := fm.Attributes["version"].(schema.Int64Attribute); !ok {
		t.Error("flow_module.version must be an Int64, so it serializes as a JSON number")
	}
	envs, ok := wh.Attributes["flow_module_environments"].(schema.MapNestedAttribute)
	if !ok {
		t.Fatalf("webhook.flow_module_environments must be a map nested attribute, got %T", wh.Attributes["flow_module_environments"])
	}
	if len(envs.Validators) == 0 {
		t.Error("flow_module_environments must validate its keys, like environments does")
	}
	if _, ok := envs.NestedObject.Attributes["mock_response"]; ok {
		t.Error("FlowModuleEnvironment has no mockResponse; the schema must not invent one")
	}
}

// fmSummaries renders findings as "E: summary" / "W: summary" lines, for assertions that care about
// severity.
func fmSummaries(fs []flowFinding) string {
	var b strings.Builder
	for _, f := range fs {
		if f.fatal {
			b.WriteString("E: ")
		} else {
			b.WriteString("W: ")
		}
		b.WriteString(f.summary + "\n")
	}
	return b.String()
}

func jsonView(t *testing.T, s string) flowModuleView {
	t.Helper()
	var wh map[string]any
	if err := json.Unmarshal([]byte(s), &wh); err != nil {
		t.Fatal(err)
	}
	return flowModuleViewFromJSON(wh)
}

func TestFlowModuleFindings_ValidConfigIsSilent(t *testing.T) {
	if got := flowModuleFindings(flowModuleTyped().flowModuleView()); len(got) != 0 {
		t.Errorf("typed: a valid flow-module webhook produced findings:\n%s", fmSummaries(got))
	}
	if got := flowModuleFindings(jsonView(t, flowModuleJSON)); len(got) != 0 {
		t.Errorf("webhook_json: a valid flow-module webhook produced findings:\n%s", fmSummaries(got))
	}
	// The exact shape the live acceptance test creates must pass, or the gate blocks a known-good config.
	live := `{"implementation":"flow-module","sendContext":true,"flowModule":{"moduleId":"zzprobe-module-does-not-exist","alias":"$LATEST","mockResponse":"{\"ok\":true}"}}`
	if got := flowModuleFindings(jsonView(t, live)); len(got) != 0 {
		t.Errorf("the live-verified shape produced findings:\n%s", fmSummaries(got))
	}
	// An external webhook has nothing to say about flow modules.
	if got := flowModuleFindings(liveWebhookTyped().flowModuleView()); len(got) != 0 {
		t.Errorf("an external webhook produced flow-module findings:\n%s", fmSummaries(got))
	}
}

func TestFlowModuleFindings_Rules(t *testing.T) {
	cases := []struct {
		name, json string
		want       string // "E: <summary>" or "W: <summary>"
	}{
		// Only a warning on the module itself: the backend rule applies to environment entries alone.
		{"alias and version on the module",
			`{"implementation":"flow-module","flowModule":{"moduleId":"m","alias":"$LATEST","version":2}}`,
			"W: Flow module sets both alias and version"},
		{"alias and version on an environment",
			`{"implementation":"flow-module","flowModule":{"moduleId":"m"},"flowModuleEnvironments":{"development":{"alias":"a","version":1}}}`,
			"E: Flow module sets both alias and version"},
		{"version below 1",
			`{"implementation":"flow-module","flowModule":{"moduleId":"m","version":0}}`,
			"E: Flow module version must be 1 or greater"},
		{"empty module id",
			`{"implementation":"flow-module","flowModule":{"moduleId":""}}`,
			"E: Flow module id has an invalid length"},
		{"module id over 256",
			`{"implementation":"flow-module","flowModule":{"moduleId":"` + strings.Repeat("m", 257) + `"}}`,
			"E: Flow module id has an invalid length"},
		{"mock response that does not parse",
			`{"implementation":"flow-module","flowModule":{"moduleId":"m","mockResponse":"{not json"}}`,
			"E: Flow module mock response is not valid JSON"},
		{"mock response as an object",
			`{"implementation":"flow-module","flowModule":{"moduleId":"m","mockResponse":{"ok":true}}}`,
			"W: Flow module mock response is not a string"},
		{"flow-module with no module",
			`{"implementation":"flow-module"}`,
			"E: Flow-module webhook names no flow module"},
		{"environments that name no module",
			`{"implementation":"flow-module","flowModuleEnvironments":{"production":{"alias":"$LATEST"}}}`,
			"W: Flow-module webhook names no flow module"},
		{"flow module on an external webhook",
			`{"implementation":"external","url":"https://x","flowModule":{"moduleId":"m"}}`,
			"W: Flow module configured on a webhook that is not a flow module"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := fmSummaries(flowModuleFindings(jsonView(t, c.json)))
			if !strings.Contains(got, c.want) {
				t.Errorf("want %q, got:\n%s", c.want, got)
			}
		})
	}
}

// The typed block goes through the same rules, reported under the Terraform attribute names.
func TestFlowModuleFindings_TypedUsesTerraformNames(t *testing.T) {
	w := flowModuleTyped()
	prod := w.FlowModuleEnvironments["production"]
	prod.Alias = types.StringValue("$LATEST") // version is already set
	w.FlowModuleEnvironments["production"] = prod
	got := flowModuleFindings(w.flowModuleView())
	if len(got) != 1 || !got[0].fatal {
		t.Fatalf("want one error, got:\n%s", fmSummaries(got))
	}
	if !strings.Contains(got[0].detail, "webhook.flow_module_environments") || strings.Contains(got[0].detail, "flowModule") {
		t.Errorf("the typed block's diagnostic must name `webhook.flow_module_environments`, got: %s", got[0].detail)
	}
}

// A value computed during this apply is unknown at plan time and must not trip a rule: that would
// make the provider unusable with interpolation.
func TestFlowModuleFindings_UnknownValuesAreNotJudged(t *testing.T) {
	w := &webhookModel{
		Implementation: types.StringValue("flow-module"),
		FlowModule: &webhookFlowModuleModel{
			ModuleID:     types.StringUnknown(),
			Alias:        types.StringValue("$LATEST"),
			Version:      types.Int64Unknown(),
			MockResponse: types.StringUnknown(),
		},
	}
	if got := flowModuleFindings(w.flowModuleView()); len(got) != 0 {
		t.Errorf("unknown values produced findings:\n%s", fmSummaries(got))
	}
}

// --- Generative Journey tools in the build pre-flight ---------------------

// withJourneyTools returns the fixtures with tools attached to the real agent's Generative Journey
// node, so the check runs against a genuine node shape rather than an invented one.
func withJourneyTools(t *testing.T, tools ...map[string]any) preflightInputs {
	t.Helper()
	in := loadPreflightFixtures(t)
	for _, flowID := range sortedFlowIDs(in.flows) {
		nodes, _ := in.flows[flowID]["nodes"].(map[string]any)
		for _, nodeID := range sortedAnyKeys(nodes) {
			node, _ := nodes[nodeID].(map[string]any)
			md, _ := node["metadata"].(map[string]any)
			gj, ok := md["generativeJourney"].(map[string]any)
			if !ok {
				continue
			}
			list := make([]any, 0, len(tools))
			for _, tool := range tools {
				list = append(list, tool)
			}
			gj["tools"] = list
			return in
		}
	}
	t.Fatal("the fixture has no Generative Journey node; it is meant to be the real agent")
	return in
}

func someDataRequestID(t *testing.T, in preflightInputs) string {
	t.Helper()
	for id := range in.dataRequests {
		return id
	}
	t.Fatal("the fixture has no data requests")
	return ""
}

func TestPreflightJourneyToolsResolvingAreSilent(t *testing.T) {
	in := loadPreflightFixtures(t)
	drID := someDataRequestID(t, in)
	var kbID string
	for id := range in.knowledgeBases {
		kbID = id
	}
	var flowID string
	for id := range in.flows {
		flowID = id
	}
	// An empty id would fail the UUID rule and read as a false positive, so say what is missing.
	if kbID == "" || flowID == "" {
		t.Fatalf("the fixture needs at least one knowledge base and one flow (got kb %q, flow %q)", kbID, flowID)
	}
	in = withJourneyTools(t,
		map[string]any{"type": "dataRequest", "dataRequest": map[string]any{"dataRequestId": drID}, "timeoutMs": 5000.0},
		map[string]any{"type": "dataRequest", "dataRequest": map[string]any{"variableId": drID}},
		map[string]any{"type": "knowledgeBase", "knowledgeBaseId": kbID},
		map[string]any{"type": "flow", "flowId": flowID},
		map[string]any{"type": "modality", "modalityId": "anything"},
	)
	if got := preflightApplication(in); len(got) != 0 {
		t.Errorf("tools that all resolve produced findings — each would block a working build:\n%s", fmSummaries(got))
	}
}

func TestPreflightJourneyToolsCatchMissingReferences(t *testing.T) {
	in := withJourneyTools(t,
		map[string]any{"type": "dataRequest", "dataRequest": map[string]any{"dataRequestId": "noSuchDataRequest"}},
		map[string]any{"type": "knowledgeBase", "knowledgeBaseId": "Policies KB"},
		map[string]any{"type": "knowledgeBase", "knowledgeBaseId": "00000000-0000-4000-8000-000000000000"},
		map[string]any{"type": "flow", "flowId": "noSuchFlow"},
	)
	got := fmSummaries(preflightApplication(in))
	for _, want := range []string{
		"E: Generative Journey tool invokes a data request that does not exist",
		// Warnings: the knowledge base tool shape is from the SDK model only, not live-verified.
		"W: Generative Journey tool references a knowledge base by name instead of id",
		"W: Generative Journey tool references a knowledge base that does not exist",
		// A warning: whether a flow tool must be attached has not been measured.
		"W: Generative Journey tool names a flow not attached to this application",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

// --- tool timeoutMs at plan time ------------------------------------------

func journeyFlow(tools string) string {
	return `{"s":{"type":"start","childNodes":[{"nodeId":"gj"}]},` +
		`"gj":{"type":"generative_journey","childNodes":[],"metadata":{"generativeJourney":{"tools":` + tools + `}}}}`
}

func TestFlowValidatorChecksToolTimeout(t *testing.T) {
	for _, ok := range []string{`[]`, `[{"type":"dataRequest"}]`, `[{"type":"flow","timeoutMs":1}]`, `[{"type":"flow","timeoutMs":30000}]`} {
		if got := findingsFor(t, journeyFlow(ok), nil, false); len(got) != 0 {
			t.Errorf("%s: a valid timeout produced findings:\n%s", ok, summaries(got))
		}
	}
	for _, bad := range []string{`[{"timeoutMs":0}]`, `[{"timeoutMs":30001}]`, `[{"timeoutMs":1.5}]`, `[{"timeoutMs":"5000"}]`} {
		got := findingsFor(t, journeyFlow(bad), nil, false)
		if len(got) != 1 || got[0].fatal || !strings.Contains(got[0].summary, "timeout is out of range") {
			t.Errorf("%s: want one out-of-range warning, got:\n%s", bad, fmSummaries(got))
		}
	}
}

// End to end through the real Terraform CLI and the local fake API (write_only_e2e_test.go): the typed
// block reaches the API in the SDK's shape, re-plans clean, and the alias/version rule fires from
// ValidateConfig at plan time, before any request.
func TestFlowModuleTyped_EndToEnd(t *testing.T) {
	requireTerraformBinary(t)
	fake := newFakeACXD()
	srv := httptest.NewServer(fake)
	defer srv.Close()

	cfg := func(devAlias string) string {
		return woProviderBlock(srv.URL) + `
resource "acxd_data_request" "fm" {
  data_request_id = "zzprobeTypedFlowModule"
  type            = "object"
  webhook = {
    implementation = "flow-module"
    flow_module = {
      module_id     = "zzprobe-module-does-not-exist"
      alias         = "$LATEST"
      mock_response = jsonencode({ ok = true })
    }
    flow_module_environments = {
      development = { module_id = "zzprobe-module-does-not-exist", version = 2` + devAlias + ` }
    }
  }
}`
	}

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			// First, not last: the post-test destroy reuses the final step's config, which must be valid.
			{
				Config:      cfg(`, alias = "$LATEST"`),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`Flow module sets both alias and version`),
			},
			{
				Config: cfg(""),
				Check: func(*terraform.State) error {
					for _, want := range []string{
						`"flowModule":{"alias":"$LATEST","mockResponse":"{\"ok\":true}","moduleId":"zzprobe-module-does-not-exist"}`,
						`"flowModuleEnvironments":{"development":{"moduleId":"zzprobe-module-does-not-exist","version":2}}`,
					} {
						if !fake.sawInWrites(want) {
							return fmt.Errorf("the API never received %s; writes: %v", want, fake.received)
						}
					}
					return nil
				},
			},
			{Config: cfg(""), PlanOnly: true},
		},
	})
}

// --- the live agent that uses a flow module as a tool ---------------------

// journeyToolsAgent is testdata/preflight/journey_tools_agent.json: a live, serving agent whose
// Generative Journey calls a flow-module data request through a `dataRequest` tool. It is the only
// fixture with a non-empty `tools` list, so it is what keeps the tool checks honest.
type journeyToolsAgent struct {
	Flows            map[string]map[string]any `json:"flows"`
	ContextVariables []string                  `json:"contextVariables"`
	DataRequests     map[string]map[string]any `json:"dataRequests"`
	KnowledgeBases   []string                  `json:"knowledgeBases"`
}

func loadJourneyToolsAgent(t *testing.T) (journeyToolsAgent, preflightInputs) {
	t.Helper()
	raw, err := os.ReadFile("testdata/preflight/journey_tools_agent.json")
	if err != nil {
		t.Skipf("journey tools fixture missing (%v)", err)
	}
	var a journeyToolsAgent
	if err := json.Unmarshal(raw, &a); err != nil {
		t.Fatalf("journey tools fixture is not valid JSON: %v", err)
	}
	in := preflightInputs{
		flows:            a.Flows,
		dataRequests:     a.DataRequests,
		contextVariables: map[string]bool{},
		knowledgeBases:   map[string]bool{},
	}
	for _, c := range a.ContextVariables {
		in.contextVariables[c] = true
	}
	for _, k := range a.KnowledgeBases {
		in.knowledgeBases[k] = true
	}
	return a, in
}

// The serving agent must pass every check in silence: the build pre-flight, the plan-time flow
// validator and the flow-module webhook rules. Any finding here is a false positive that would block a
// build that works.
func TestJourneyToolsAgentIsSilent(t *testing.T) {
	a, in := loadJourneyToolsAgent(t)
	refs := 0
	for _, flow := range a.Flows {
		nodes, _ := flow["nodes"].(map[string]any)
		refs += len(journeyToolRefs(nodes))
	}
	if refs == 0 {
		t.Fatal("the fixture's Generative Journey has no tool references; it is meant to be the live tool-using agent")
	}
	if got := preflightApplication(in); len(got) != 0 {
		t.Errorf("the pre-flight flagged a live, serving agent:\n%s", fmSummaries(got))
	}
	for id, flow := range a.Flows {
		nodes, _ := json.Marshal(flow["nodes"])
		untrained, _ := flow["untrained"].(bool)
		if got := findingsFor(t, string(nodes), nil, untrained); len(got) != 0 {
			t.Errorf("flow %s: the plan-time validator flagged a live flow:\n%s", id, fmSummaries(got))
		}
	}
	for id, dr := range a.DataRequests {
		wh, _ := dr["webhook"].(map[string]any)
		if got := flowModuleFindings(flowModuleViewFromJSON(wh)); len(got) != 0 {
			t.Errorf("data request %s: the flow-module rules flagged a live webhook:\n%s", id, fmSummaries(got))
		}
	}
}

// Removing the data request the live tool calls must be caught, which proves the check reads the tool
// shape the service actually returns (`dataRequest.dataRequestId`).
func TestJourneyToolsAgentCatchesMissingToolDataRequest(t *testing.T) {
	_, in := loadJourneyToolsAgent(t)
	in.dataRequests = map[string]map[string]any{}
	got := fmSummaries(preflightApplication(in))
	if !strings.Contains(got, "E: Generative Journey tool invokes a data request that does not exist") {
		t.Errorf("removing the tool's data request was not reported:\n%s", got)
	}
}
