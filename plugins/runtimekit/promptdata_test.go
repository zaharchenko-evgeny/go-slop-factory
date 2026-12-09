package runtimekit

import (
	"reflect"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestPromptDataExposesEveryDeclaredNamespace(t *testing.T) {
	cw := &core.CompiledWorkflow{FactNamespaces: []string{"incident", "ask"}}
	facts := core.Facts{Task: core.TaskFacts{ID: "42", Title: "t"}}
	facts.SetNamespace("incident", map[string]any{"severity": "sev1"})
	facts.SetNamespace("ask", map[string]any{"notified": true})

	data := PromptData(core.Definition{}, cw, "engine", "dev", facts, map[string]any{"ask": nil})

	if got, want := data["incident"], any(map[string]any{"severity": "sev1"}); !reflect.DeepEqual(got, want) {
		t.Errorf("incident = %v, want %v", got, want)
	}
	if _, ok := data["ask"]; ok {
		t.Errorf("a nil ask extra must keep the ask fact namespace out of the data")
	}
	if task, _ := data["task"].(map[string]any); task["id"] != "42" {
		t.Errorf("task = %v, want the task shape", data["task"])
	}
}

func TestPromptDataExtrasReplaceKeys(t *testing.T) {
	cw := &core.CompiledWorkflow{FactNamespaces: []string{"ask"}}
	facts := core.Facts{}
	facts.SetNamespace("ask", map[string]any{"notified": true})

	data := PromptData(core.Definition{}, cw, "engine", "dev", facts, map[string]any{"ask": map[string]any{"enabled": true}, "branch": "b"})

	if got, want := data["ask"], any(map[string]any{"enabled": true}); !reflect.DeepEqual(got, want) {
		t.Errorf("ask = %v, want the extra", got)
	}
	if data["branch"] != "b" || data["node"] != "dev" || data["env"] != "engine" {
		t.Errorf("core keys = %v", data)
	}
}
