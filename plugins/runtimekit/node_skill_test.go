package runtimekit_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func reviewDescription() core.NodeDescription {
	return core.NodeDescription{
		Node: "review",
		Outcomes: []core.OutcomeDescription{{
			Name: "approve",
			If:   `pr.ci == "pass"`,
			Else: "changes",
			Inputs: []core.InputSpec{{
				Var: "$run.summary", Field: "summary", Flag: "--summary", Type: core.ArgString, Description: "review summary text",
			}},
			Effects: []core.EffectDescription{{Kind: "review.put", Target: "pr"}, {Kind: core.EffectStageSet}},
			Stage:   "approved",
			Command: `factory outcome approve --summary "..."`,
		}, {
			Name:    "changes",
			Effects: []core.EffectDescription{{Kind: core.EffectStageSet}},
			Stage:   "changes-requested",
			Command: "factory outcome changes",
		}, {
			Name:    "questions",
			Inputs:  []core.InputSpec{{Var: "$run.questions", Field: "questions", Flag: "--questions", Type: core.ArgString}},
			Effects: []core.EffectDescription{{Kind: "comment.put"}},
			Command: `factory outcome questions --questions "..."`,
		}},
	}
}

func TestWriteNodeSkill(t *testing.T) {
	dir := t.TempDir()
	skill, err := runtimekit.WriteNodeSkill(dir, reviewDescription(), "in-review", nil)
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
	want := runtimekit.RenderNodeInstructions(reviewDescription(), "in-review", nil)
	if !strings.HasPrefix(s, "---\nname: factory-node\n") || !strings.HasSuffix(s, want) {
		t.Fatalf("node skill is not the node instructions under a skill header:\n%s", s)
	}
}

func TestRenderNodeInstructions(t *testing.T) {
	s := runtimekit.RenderNodeInstructions(reviewDescription(), "in-review", nil)
	for _, want := range []string{
		"## Node `review`",
		"launched in stage `in-review`",
		"never pass `--task`, `--node`, `--env`, `--tracker` or `--apply`",
		"#### `approve`",
		"- Command: `factory outcome approve --summary \"...\"`",
		"- Flag `--summary` (string): review summary text",
		"- If `pr.ci == \"pass\"`: effects `review.put` on `pr`, `stage.set`; moves the task to stage `approved`.",
		"- Otherwise (the effects of `changes`): effects `stage.set`; moves the task to stage `changes-requested`.",
		"#### `questions`",
		"- Result: effects `comment.put`; no stage move is declared, so the task stays in its stage.",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("instructions missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "factory ask") {
		t.Fatalf("ask guidance must appear only when the node may ask:\n%s", s)
	}

	ask := &runtimekit.NodeAsk{Command: `factory ask tracker "<question>" --wait 30m`, FallbackOutcome: "questions"}
	s = runtimekit.RenderNodeInstructions(reviewDescription(), "in-review", ask)
	want := "- `factory ask tracker \"<question>\" --wait 30m` asks a person (omit `--wait` to notify without waiting). " +
		"If the wait times out (exit 124), report outcome `questions`: `factory outcome questions --questions \"...\"`."
	if !strings.Contains(s, want) {
		t.Fatalf("instructions missing ask guidance %q:\n%s", want, s)
	}
}
