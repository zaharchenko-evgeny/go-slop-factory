package runtimekit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// NodeAsk is the `factory ask` guidance of node instructions: the command to run and the outcome to
// report when the wait times out.
type NodeAsk struct {
	Command         string
	FallbackOutcome string
}

// RenderNodeInstructions renders the run instructions of a node from core.DescribeNode: the stage the
// run launched in, the commands it may run, and every outcome with its command, flags, guard, effects
// and stage move. ask is nil when the node may not ask. The run prompt, the factory-node skill,
// `factory begin` and `factory describe` all show this text.
func RenderNodeInstructions(desc core.NodeDescription, launchStage string, ask *NodeAsk) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Node `%s`\n\n", desc.Node)
	if launchStage != "" {
		fmt.Fprintf(&b, "This run of node `%s` launched in stage `%s`.", desc.Node, launchStage)
	} else {
		fmt.Fprintf(&b, "This is a run of node `%s`.", desc.Node)
	}
	b.WriteString(" The run's `FACTORY_*` environment variables bind the task, node, environment and tracker, so never pass `--task`, `--node`, `--env` or `--tracker`.\n\n")
	b.WriteString("- `factory describe` lists these outcomes, their effects and flags again (`factory --json describe` includes these instructions).\n")
	b.WriteString("- `factory outcome <name> [flags]` reports exactly one outcome below and applies it at once. A missing or invalid flag fails with exit 2 and leaves the task unchanged. Exit 10 means that the task has left this stage: stop, nothing was applied.\n")
	b.WriteString("- People read your texts (a summary, a question, a reason) as messages in the task. Write them like a colleague in a chat: whole sentences, in the language of the task, the point first, without headings, labels, step names or run IDs.\n")
	if len(desc.Actions) > 0 {
		b.WriteString("- `factory do <name> [flags]` applies an action below at once, as often as you need, and you go on working. It neither ends the run nor pushes your commits: still report an outcome at the end.\n")
	}
	if ask != nil {
		fmt.Fprintf(&b, "- `%s` asks a person (omit `--wait` to notify without waiting).", ask.Command)
		if ask.FallbackOutcome != "" {
			fmt.Fprintf(&b, " If the wait times out (exit 124), report outcome `%s`", ask.FallbackOutcome)
			if fb, ok := findOutcome(desc, ask.FallbackOutcome); ok {
				fmt.Fprintf(&b, ": `%s`", fb.Command)
			}
			b.WriteString(".")
		}
		b.WriteString("\n")
	}
	b.WriteString("\n### Outcomes\n")
	if len(desc.Outcomes) == 0 {
		b.WriteString("\nThis node declares no outcomes.\n")
	}
	for _, o := range desc.Outcomes {
		renderReport(&b, desc, o, outcomeResult)
	}
	if len(desc.Actions) > 0 {
		b.WriteString("\n### Actions\n")
	}
	for _, a := range desc.Actions {
		renderReport(&b, desc, a, func(a core.OutcomeDescription) string { return effectList(a) + "; you go on working." })
	}
	return b.String()
}

// renderReport writes the section of an outcome or an action; result says what its effects lead to.
func renderReport(b *strings.Builder, desc core.NodeDescription, o core.OutcomeDescription, result func(core.OutcomeDescription) string) {
	fmt.Fprintf(b, "\n#### `%s`\n\n", o.Name)
	if o.Description != "" {
		fmt.Fprintf(b, "- When: %s\n", o.Description)
	}
	fmt.Fprintf(b, "- Command: `%s`\n", o.Command)
	for _, in := range o.Inputs {
		fmt.Fprintf(b, "- Flag `%s` (%s)", in.Flag, in.Type)
		if in.Description != "" {
			fmt.Fprintf(b, ": %s", in.Description)
		}
		b.WriteString("\n")
	}
	if o.If == "" {
		fmt.Fprintf(b, "- Result: %s\n", result(o))
		return
	}
	fmt.Fprintf(b, "- If `%s`: %s\n", o.If, result(o))
	if o.Else == "" {
		b.WriteString("- Otherwise: nothing is applied.\n")
	} else if fb, ok := findOutcome(desc, o.Else); ok {
		fmt.Fprintf(b, "- Otherwise (the effects of `%s`): %s\n", o.Else, outcomeResult(fb))
	}
}

// outcomeResult names the effects of o and the stage it moves the task to.
func outcomeResult(o core.OutcomeDescription) string {
	if o.Stage == "" {
		return effectList(o) + "; no stage move is declared, so the task stays in its stage."
	}
	return fmt.Sprintf("%s; moves the task to stage `%s`.", effectList(o), o.Stage)
}

func effectList(o core.OutcomeDescription) string {
	kinds := make([]string, 0, len(o.Effects))
	for _, ef := range o.Effects {
		if ef.Target != "" {
			kinds = append(kinds, fmt.Sprintf("`%s` on `%s`", ef.Kind, ef.Target))
		} else {
			kinds = append(kinds, fmt.Sprintf("`%s`", ef.Kind))
		}
	}
	if len(kinds) == 0 {
		return "no effects"
	}
	return "effects " + strings.Join(kinds, ", ")
}

func findOutcome(desc core.NodeDescription, name string) (core.OutcomeDescription, bool) {
	for _, o := range desc.Outcomes {
		if o.Name == name {
			return o, true
		}
	}
	return core.OutcomeDescription{}, false
}

// RenderNodeSkill renders the per-run factory-node SKILL.md: the node instructions under a skill header.
func RenderNodeSkill(desc core.NodeDescription, launchStage string, ask *NodeAsk) string {
	return fmt.Sprintf("---\nname: factory-node\ndescription: Valid outcomes, actions, effects, and exact flags for node %s.\n---\n\n", desc.Node) +
		RenderNodeInstructions(desc, launchStage, ask)
}

// WriteNodeSkill writes the generated per-run node skill to destDir/factory-node/SKILL.md.
func WriteNodeSkill(destDir string, desc core.NodeDescription, launchStage string, ask *NodeAsk) (Skill, error) {
	dir := filepath.Join(destDir, "factory-node")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Skill{}, err
	}
	skill := Skill{Name: "factory-node", Path: filepath.Join(dir, "SKILL.md")}
	return skill, os.WriteFile(skill.Path, []byte(RenderNodeSkill(desc, launchStage, ask)), 0o644)
}
