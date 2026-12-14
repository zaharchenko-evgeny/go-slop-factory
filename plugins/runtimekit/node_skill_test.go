package runtimekit_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestWriteNodeSkill(t *testing.T) {
	desc := core.NodeDescription{
		Node:         "review",
		Agent:        "reviewer",
		Environments: []string{"main"},
		Outcomes: []core.OutcomeDescription{{
			Name: "approve",
			If:   `pr.ci == "pass"`,
			Else: "changes",
			Inputs: []core.InputSpec{{
				Var:         "$run.summary",
				Field:       "summary",
				Type:        core.ArgString,
				Description: "review summary text",
			}},
			Effects: []core.EffectDescription{{Kind: "review.put", Target: "pr"}},
		}},
	}
	dir := t.TempDir()
	skill, err := runtimekit.WriteNodeSkill(dir, desc, "in-review")
	if err != nil {
		t.Fatal(err)
	}
	if skill.Path != filepath.Join(dir, "factory-node", "SKILL.md") {
		t.Fatalf("skill path = %q", skill.Path)
	}
	raw, err := os.ReadFile(skill.Path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	for _, want := range []string{
		"name: factory-node",
		"# Node `review`",
		"Stage: `in-review`",
		"### `approve`",
		"`if: pr.ci == \"pass\"` (else: `changes`)",
		"`review.put` (on `pr`)",
		"Input `summary` (`--summary`, `string`): review summary text",
		"`factory outcome approve --summary <summary>`",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("node skill missing %q:\n%s", want, s)
		}
	}
}
