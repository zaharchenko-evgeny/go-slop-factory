package core

import (
	"fmt"
	"sort"
	"strings"
)

// InputSpec describes one payload field an outcome's effects consume from OutcomeReport.
type InputSpec struct {
	Var   string `json:"var"`   // e.g. "$run.summary"
	Field string `json:"field"` // e.g. "summary"
	Flag  string `json:"flag"`  // e.g. "--summary"
}

// EffectDescription summarizes one effect template declared on an outcome.
type EffectDescription struct {
	Kind   string         `json:"kind"`
	Target string         `json:"target,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
	Expect map[string]any `json:"expect,omitempty"`
}

// OutcomeDescription describes one valid outcome for a node, its guard, required inputs, and effects.
type OutcomeDescription struct {
	Name       string              `json:"name"`
	If         string              `json:"if,omitempty"`
	Else       string              `json:"else,omitempty"`
	Inputs     []InputSpec         `json:"inputs,omitempty"`
	Effects    []EffectDescription `json:"effects,omitempty"`
	ExampleCmd string              `json:"example_cmd"`
}

// NodeDescription is the machine- and human-readable contract for one workflow node.
type NodeDescription struct {
	Node         string               `json:"node"`
	Agent        string               `json:"agent"`
	Output       string               `json:"output,omitempty"`
	When         string               `json:"when,omitempty"`
	Environments []string             `json:"environments,omitempty"`
	Settings     map[string]any       `json:"settings,omitempty"`
	Outcomes     []OutcomeDescription `json:"outcomes"`
}

var runVarToFlag = map[string]string{
	"note":          "--note",
	"summary":       "--summary",
	"reason":        "--reason",
	"verdict":       "--verdict",
	"questions":     "--questions",
	"walkthrough":   "--walkthrough",
	"message":       "--message",
	"failing_check": "--failing-check",
	"size_estimate": "--size-estimate",
	"reviewers":     "--reviewers",
	"children":      "--children-file",
	"lessons":       "--lesson",
}

// DescribeNode inspects a compiled workflow node and returns its valid outcomes,
// their effects, and the exact payload inputs/CLI flags derived from its effect templates.
func DescribeNode(cw *CompiledWorkflow, nodeName string) (NodeDescription, error) {
	if cw == nil {
		return NodeDescription{}, fmt.Errorf("workflow is nil")
	}
	node, ok := cw.Definition.Workflow.Nodes[nodeName]
	if !ok {
		return NodeDescription{}, fmt.Errorf("unknown node %q", nodeName)
	}
	envs := cw.Definition.Workflow.EffectiveEnvironments(node, cw.Definition.Factory.Environments)
	sort.Strings(envs)

	outcomeNames := make([]string, 0, len(node.Outcomes))
	for name := range node.Outcomes {
		outcomeNames = append(outcomeNames, name)
	}
	sort.Strings(outcomeNames)

	outcomes := make([]OutcomeDescription, 0, len(outcomeNames))
	for _, oname := range outcomeNames {
		spec := node.Outcomes[oname]
		compiled, err := compileEffects(spec.Do)
		if err != nil {
			return NodeDescription{}, fmt.Errorf("node %q outcome %q: %w", nodeName, oname, err)
		}
		effDescs := make([]EffectDescription, 0, len(compiled))
		inputSet := map[string]InputSpec{}
		for _, cef := range compiled {
			effDescs = append(effDescs, EffectDescription{
				Kind:   cef.Kind,
				Target: cef.Target,
				Args:   cef.Args,
				Expect: cef.Expect,
			})
			collectRunInputs(cef.Args, inputSet)
			collectRunInputs(cef.Expect, inputSet)
		}
		inputKeys := make([]string, 0, len(inputSet))
		for k := range inputSet {
			inputKeys = append(inputKeys, k)
		}
		sort.Strings(inputKeys)
		inputs := make([]InputSpec, 0, len(inputKeys))
		for _, k := range inputKeys {
			inputs = append(inputs, inputSet[k])
		}
		outcomes = append(outcomes, OutcomeDescription{
			Name:       oname,
			If:         spec.If,
			Else:       spec.Else,
			Inputs:     inputs,
			Effects:    effDescs,
			ExampleCmd: buildExampleOutcomeCmd(oname, inputs),
		})
	}

	return NodeDescription{
		Node:         nodeName,
		Agent:        node.Agent,
		Output:       node.Output,
		When:         node.When,
		Environments: envs,
		Settings:     node.Settings,
		Outcomes:     outcomes,
	}, nil
}

// ValidateOutcome checks that outcome is declared on nodeName, listing valid choices on error.
func ValidateOutcome(cw *CompiledWorkflow, nodeName, outcome string) error {
	if cw == nil {
		return fmt.Errorf("workflow is nil")
	}
	node, ok := cw.Definition.Workflow.Nodes[nodeName]
	if !ok {
		return fmt.Errorf("unknown node %q", nodeName)
	}
	if _, ok := node.Outcomes[outcome]; ok {
		return nil
	}
	valid := make([]string, 0, len(node.Outcomes))
	for k := range node.Outcomes {
		valid = append(valid, k)
	}
	sort.Strings(valid)
	return fmt.Errorf("unknown outcome %q for node %q (valid: %s)", outcome, nodeName, strings.Join(valid, ", "))
}

func collectRunInputs(v any, out map[string]InputSpec) {
	switch tv := v.(type) {
	case string:
		if strings.HasPrefix(tv, "$run.") {
			field := strings.TrimPrefix(tv, "$run.")
			flagName := runVarToFlag[field]
			if flagName == "" {
				flagName = "--" + strings.ReplaceAll(field, "_", "-")
			}
			out[field] = InputSpec{Var: tv, Field: field, Flag: flagName}
		}
	case map[string]any:
		for _, mv := range tv {
			collectRunInputs(mv, out)
		}
	case []any:
		for _, item := range tv {
			collectRunInputs(item, out)
		}
	}
}

func buildExampleOutcomeCmd(outcome string, inputs []InputSpec) string {
	parts := []string{"factory", "outcome", outcome}
	for _, in := range inputs {
		switch in.Field {
		case "size_estimate":
			parts = append(parts, in.Flag, "120")
		case "reviewers":
			parts = append(parts, in.Flag, "alice,bob")
		case "children":
			parts = append(parts, in.Flag, "children.json")
		default:
			parts = append(parts, in.Flag, fmt.Sprintf("<%s>", in.Field))
		}
	}
	return strings.Join(parts, " ")
}
