package runtimekit_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// TestReadTrajectory reads one short run as each harness logs it: the agent thinks, runs a command that
// fails, and says so.
func TestReadTrajectory(t *testing.T) {
	logs := map[string]string{
		"claude": `{"type":"system","subtype":"init","model":"m-1","claude_code_version":"2.1.0"}
warning: a line of stderr
{"type":"assistant","message":{"id":"a","role":"assistant","content":[{"type":"thinking","thinking":"try it"}]}}
{"type":"assistant","message":{"id":"a","role":"assistant","content":[{"type":"tool_use","id":"c1","name":"Bash","input":{"command":"make"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":[{"type":"text","text":"no rule"}],"is_error":true}]}}
{"type":"assistant","message":{"id":"b","role":"assistant","content":[{"type":"text","text":"it failed"}]}}
{"type":"result","result":"it failed","usage":{"input_tokens":1}}`,
		"pi": `{"type":"session","version":3,"id":"s"}
{"type":"message_end","message":{"role":"user","content":"do it"}}
{"type":"message_update","message":{"role":"assistant","content":[{"type":"thinking","thinking":"tr"}]}}
{"type":"message_end","message":{"role":"assistant","model":"m-1","content":[{"type":"thinking","thinking":"try it"},{"type":"toolCall","id":"c1","name":"Bash","arguments":{"command":"make"}}]}}
{"type":"message_end","message":{"role":"toolResult","toolCallId":"c1","toolName":"Bash","content":[{"type":"text","text":"no rule"}],"isError":true}}
{"type":"message_end","message":{"role":"assistant","model":"m-1","content":[{"type":"text","text":"it failed"}]}}
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"it failed"}]}}`,
	}
	want := `[{"step_id":1,"source":"user","message":"do it"},` +
		`{"step_id":2,"source":"agent","message":"","reasoning_content":"try it","tool_calls":[{"tool_call_id":"c1","function_name":"Bash","arguments":{"command":"make"}}],` +
		`"observation":{"results":[{"source_call_id":"c1","content":"no rule","extra":{"is_error":true}}]}},` +
		`{"step_id":3,"source":"agent","message":"it failed"}]`
	for name, log := range logs {
		t.Run(name, func(t *testing.T) {
			got, err := runtimekit.ReadTrajectory("do it", strings.NewReader(log))
			if err != nil {
				t.Fatal(err)
			}
			if steps, _ := json.Marshal(got.Steps); string(steps) != want {
				t.Errorf("steps = %s\nwant    %s", steps, want)
			}
			if got.Agent.ModelName != "m-1" {
				t.Errorf("model = %q", got.Agent.ModelName)
			}
		})
	}
}

func TestReadTrajectoryOfCodex(t *testing.T) {
	got, err := runtimekit.ReadTrajectory("do it", strings.NewReader(`{"type":"thread.started","thread_id":"t"}
{"type":"item.completed","item":{"id":"i0","type":"reasoning","text":"try it"}}
{"type":"item.started","item":{"id":"i1","type":"command_execution","command":"make","status":"in_progress"}}
{"type":"item.completed","item":{"id":"i1","type":"command_execution","command":"make","aggregated_output":"no rule","exit_code":2,"status":"failed"}}
{"type":"item.completed","item":{"id":"i2","type":"agent_message","text":"it failed"}}
{"type":"turn.completed","usage":{"input_tokens":1}}`))
	if err != nil || len(got.Steps) != 4 {
		t.Fatalf("steps = %+v, %v", got.Steps, err)
	}
	run := got.Steps[2]
	if run.ToolCalls[0].Name != "command_execution" || run.ToolCalls[0].Arguments["command"] != "make" ||
		run.Observation.Results[0].Content != "no rule" || run.Observation.Results[0].Extra["is_error"] != true {
		t.Errorf("command step = %+v", run)
	}
	if got.Steps[1].Reasoning != "try it" || got.Steps[3].Message != "it failed" {
		t.Errorf("steps = %+v", got.Steps)
	}
}

// A harness without an event stream, such as shell, still gets its output into the trajectory, also when
// a line of that output is JSON.
func TestReadTrajectoryKeepsPlainOutput(t *testing.T) {
	got, err := runtimekit.ReadTrajectory("", strings.NewReader("building\n{\"type\":\"result\",\"usage\":{}}\nok\n"))
	if err != nil || len(got.Steps) != 1 || got.Steps[0].Message != "building\n{\"type\":\"result\",\"usage\":{}}\nok" {
		t.Fatalf("steps = %+v, %v", got.Steps, err)
	}
}
