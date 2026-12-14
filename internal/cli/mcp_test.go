package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestServeStdioMCP(t *testing.T) {
	var applied []core.OutcomeReport
	apply := func(_ context.Context, rep core.OutcomeReport) error {
		applied = append(applied, rep)
		return nil
	}
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"factory_outcome","arguments":{"node":"n","outcome":"done","summary":"s"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"factory_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"factory_outcome","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"bogus"}`,
	}, "\n") + "\n"
	var w bytes.Buffer
	status := func() (any, error) { return map[string]any{"stage": "dev"}, nil }
	if err := serveStdioMCP(context.Background(), strings.NewReader(in), &w, apply, nil, status); err != nil {
		t.Fatal(err)
	}
	var resps []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(w.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		resps = append(resps, m)
	}
	if len(resps) != 6 { // notification gets no reply
		t.Fatalf("want 6 responses, got %d: %s", len(resps), w.String())
	}
	if !strings.Contains(w.String(), "factory_outcome") || !strings.Contains(w.String(), "factory_status") {
		t.Fatal("tools/list missing tools")
	}
	if !strings.Contains(w.String(), `stage\":\"dev`) {
		t.Fatalf("status missing: %s", w.String())
	}
	if resps[4]["result"].(map[string]any)["isError"] != true {
		t.Fatal("empty outcome should be a tool error")
	}
	if resps[5]["error"] == nil {
		t.Fatal("unknown method should error")
	}
	if len(applied) != 1 || applied[0].Outcome != "done" || applied[0].Node != "n" || applied[0].DataString("summary") != "s" {
		t.Fatalf("applied %+v", applied)
	}
}

func TestServeStdioMCPContextCancel(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err = serveStdioMCP(ctx, pr, &bytes.Buffer{}, nil, nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestBuildMCPToolsFromDescribeNode(t *testing.T) {
	reg := core.NewRegistry()
	reg.RegisterDomain(core.Domain{
		Name: "pagerduty",
		Effects: []core.EffectSpec{{
			Kind:          "pagerduty.ack",
			DefaultTarget: "task",
			Args: map[string]core.ArgSpec{
				"incident_id": {Type: core.ArgString, Description: "PagerDuty incident ID"},
				"retries":     {Type: core.ArgInt, Description: "retry count"},
				"responders":  {Type: core.ArgStringList, Description: "responder logins"},
			},
		}},
	})
	def := core.Definition{
		Factory: core.FactoryConfig{Name: "fx"},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Nodes: map[string]core.NodeSpec{
				"oncall": {
					Agent: "bot",
					On:    []string{core.EventStageChanged},
					Outcomes: map[string]core.OutcomeSpec{
						"acked": {Do: []map[string]any{{
							"pagerduty.ack": map[string]any{
								"incident_id": "$run.incident_id",
								"retries":     "$run.retries",
								"responders":  "$run.responders",
							},
						}}},
						"skip": {Do: []map[string]any{{core.EffectStageSet: "done"}}},
					},
				},
			},
		},
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	tools := buildMCPTools(cw, "oncall")
	schema := tools[0]["inputSchema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	outcome := props["outcome"].(map[string]any)
	enums := outcome["enum"].([]string)
	if len(enums) != 2 || enums[0] != "acked" || enums[1] != "skip" {
		t.Fatalf("outcome enum = %v, want [acked skip]", enums)
	}
	if props["incident_id"].(map[string]any)["type"] != "string" || props["incident_id"].(map[string]any)["description"] != "PagerDuty incident ID" {
		t.Fatalf("incident_id prop = %#v", props["incident_id"])
	}
	if props["retries"].(map[string]any)["type"] != "integer" {
		t.Fatalf("retries prop = %#v", props["retries"])
	}
	if props["responders"].(map[string]any)["type"] != "array" {
		t.Fatalf("responders prop = %#v", props["responders"])
	}
	if _, hasOld := props["verdict"]; hasOld {
		t.Fatalf("unexpected hand-wired property verdict in %#v", props)
	}
}
