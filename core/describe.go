package core

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

// InputSpec describes one payload field an outcome's effects consume from OutcomeReport.
type InputSpec struct {
	Var         string  `json:"var"`                   // e.g. "$run.summary"
	Field       string  `json:"field"`                 // e.g. "summary"
	Flag        string  `json:"flag"`                  // e.g. "--summary"
	Type        ArgType `json:"type,omitempty"`        // e.g. "string", "integer", "string_list", "json"
	Description string  `json:"description,omitempty"` // from EffectSpec.Args[argName]
}

// EffectDescription summarizes one effect template declared on an outcome.
type EffectDescription struct {
	Kind   string         `json:"kind"`
	Target string         `json:"target,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
	Expect map[string]any `json:"expect,omitempty"`
}

// OutcomeDescription describes one valid outcome or action of a node, its guard, required inputs, and effects.
// Stage is the stage its task-targeted stage.set moves the task to, empty when it declares no move.
// Command is a `factory outcome` or `factory do` call with a sample value of the right type for every input.
type OutcomeDescription struct {
	Name        string              `json:"name"`
	Description string              `json:"description,omitempty"`
	If          string              `json:"if,omitempty"`
	Else        string              `json:"else,omitempty"`
	Inputs      []InputSpec         `json:"inputs,omitempty"`
	Effects     []EffectDescription `json:"effects,omitempty"`
	Stage       string              `json:"stage,omitempty"`
	Command     string              `json:"command"`
}

// NodeDescription is the machine- and human-readable contract for one workflow node.
type NodeDescription struct {
	Node         string               `json:"node"`
	Agent        string               `json:"agent"`
	When         string               `json:"when,omitempty"`
	Environments []string             `json:"environments,omitempty"`
	Settings     map[string]any       `json:"settings,omitempty"`
	Outcomes     []OutcomeDescription `json:"outcomes"`
	Actions      []OutcomeDescription `json:"actions,omitempty"`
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

	outcomes := make([]OutcomeDescription, 0, len(node.Outcomes))
	for _, name := range slices.Sorted(maps.Keys(node.Outcomes)) {
		spec := node.Outcomes[name]
		d := OutcomeDescription{Name: name, If: spec.If, Else: spec.Else, Description: spec.Description}
		if err := describeEffects(cw, &d, spec.Do, "outcome"); err != nil {
			return NodeDescription{}, fmt.Errorf("node %q outcome %q: %w", nodeName, name, err)
		}
		outcomes = append(outcomes, d)
	}
	var actions []OutcomeDescription
	for _, name := range slices.Sorted(maps.Keys(node.Actions)) {
		spec := node.Actions[name]
		d := OutcomeDescription{Name: name, If: spec.If, Description: spec.Description}
		if err := describeEffects(cw, &d, spec.Do, "do"); err != nil {
			return NodeDescription{}, fmt.Errorf("node %q action %q: %w", nodeName, name, err)
		}
		actions = append(actions, d)
	}

	return NodeDescription{
		Node:         nodeName,
		Agent:        node.Agent,
		When:         node.When,
		Environments: envs,
		Settings:     node.Settings,
		Outcomes:     outcomes,
		Actions:      actions,
	}, nil
}

// describeEffects fills the effects of d, their inputs, the stage they set and the command that applies them.
func describeEffects(cw *CompiledWorkflow, d *OutcomeDescription, do []map[string]any, subcommand string) error {
	compiled, err := compileEffects(do)
	if err != nil {
		return err
	}
	d.Effects = make([]EffectDescription, 0, len(compiled))
	inputs := map[string]InputSpec{}
	for _, cef := range compiled {
		if movesTask(cef) {
			d.Stage = fmt.Sprint(cef.Args["value"])
		}
		d.Effects = append(d.Effects, EffectDescription{Kind: cef.Kind, Target: cef.Target, Args: cef.Args, Expect: cef.Expect})
		collectEffectInputs(cw.EffectSpecs[cef.Kind], cef, inputs)
	}
	d.Inputs = make([]InputSpec, 0, len(inputs))
	for _, k := range slices.Sorted(maps.Keys(inputs)) {
		d.Inputs = append(d.Inputs, inputs[k])
	}
	d.Command = reportCommand(subcommand, d.Name, d.Inputs)
	return nil
}

// ValidateOutcome checks that outcome is declared on nodeName, listing valid choices on error.
func ValidateOutcome(cw *CompiledWorkflow, nodeName, outcome string) error {
	_, err := declaredReport(cw, nodeName, "outcome", outcome)
	return err
}

// ValidateOutcomeInputs checks that outcome is declared on nodeName and every $run.<field> input
// consumed by that outcome's effects is present and non-empty.
func ValidateOutcomeInputs(cw *CompiledWorkflow, nodeName, outcome, note string, data map[string]any) error {
	return validateInputs(cw, nodeName, "outcome", outcome, note, data)
}

// ValidateActionInputs is ValidateOutcomeInputs for an action.
func ValidateActionInputs(cw *CompiledWorkflow, nodeName, action, note string, data map[string]any) error {
	return validateInputs(cw, nodeName, "action", action, note, data)
}

// declaredReport returns the outcome or the action of nodeName, as what says.
func declaredReport(cw *CompiledWorkflow, nodeName, what, name string) (OutcomeDescription, error) {
	desc, err := DescribeNode(cw, nodeName)
	if err != nil {
		return OutcomeDescription{}, err
	}
	list, other, hint := desc.Outcomes, desc.Actions, "it is an action: call factory do "+name
	if what == "action" {
		list, other, hint = other, list, "it is an outcome: report it with factory outcome "+name
	}
	valid := make([]string, len(list))
	for i, d := range list {
		if d.Name == name {
			return d, nil
		}
		valid[i] = d.Name
	}
	if slices.ContainsFunc(other, func(d OutcomeDescription) bool { return d.Name == name }) {
		return OutcomeDescription{}, fmt.Errorf("unknown %s %q for node %q: %s", what, name, nodeName, hint)
	}
	if len(valid) == 0 {
		return OutcomeDescription{}, fmt.Errorf("unknown %s %q: node %q declares none", what, name, nodeName)
	}
	return OutcomeDescription{}, fmt.Errorf("unknown %s %q for node %q (valid: %s)", what, name, nodeName, strings.Join(valid, ", "))
}

func validateInputs(cw *CompiledWorkflow, nodeName, what, name, note string, data map[string]any) error {
	desc, err := declaredReport(cw, nodeName, what, name)
	if err != nil {
		return err
	}
	var missing []string
	for _, in := range desc.Inputs {
		if !outcomeInputPresent(in.Field, note, data) {
			missing = append(missing, in.Flag)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s %q for node %q requires %s", what, name, nodeName, strings.Join(missing, ", "))
	}
	return nil
}

// reportCommand writes a shell command whose sample values parse as their input types, so an agent
// can run it after replacing the values.
func reportCommand(subcommand, name string, inputs []InputSpec) string {
	parts := []string{"factory", subcommand, name}
	for _, in := range inputs {
		switch in.Type {
		case ArgBool:
			parts = append(parts, in.Flag+"=true")
		case ArgInt:
			parts = append(parts, in.Flag, "1")
		case ArgStringList:
			parts = append(parts, in.Flag, `"a,b"`)
		case ArgJSON:
			parts = append(parts, in.Flag, `'{}'`)
		default:
			parts = append(parts, in.Flag, `"..."`)
		}
	}
	return strings.Join(parts, " ")
}

func outcomeInputPresent(field, note string, data map[string]any) bool {
	if field == "note" && strings.TrimSpace(note) != "" {
		return true
	}
	v, ok := data[field]
	if !ok || v == nil {
		return false
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s) != ""
	}
	return true
}

func coreEffectArgs(kind string) map[string]ArgSpec {
	switch kind {
	case EffectStageSet:
		return map[string]ArgSpec{"value": {Type: ArgString, Description: "target stage name"}}
	case EffectRunStart:
		return map[string]ArgSpec{
			"node":   {Type: ArgString, Description: "workflow node to start"},
			"branch": {Type: ArgString, Description: "optional branch override"},
		}
	case EffectRunCancel:
		return map[string]ArgSpec{"run_id": {Type: ArgString, Description: "active run ID to cancel"}}
	default:
		return nil
	}
}

func collectEffectInputs(spec EffectSpec, cef CompiledEffect, out map[string]InputSpec) {
	args := spec.Args
	if len(args) == 0 {
		args = coreEffectArgs(cef.Kind)
	}
	for _, argKey := range slices.Sorted(maps.Keys(cef.Args)) {
		collectRunInputs(cef.Args[argKey], args[argKey], out)
	}
	collectRunInputs(cef.Expect, ArgSpec{}, out)
}

func collectRunInputs(v any, hint ArgSpec, out map[string]InputSpec) {
	walkStrings(v, func(s string) {
		field, ok := strings.CutPrefix(s, "$run.")
		if !ok {
			return
		}
		cur := out[field]
		cur.Var = s
		cur.Field = field
		cur.Flag = "--" + strings.ReplaceAll(field, "_", "-")
		if hint.Type != "" && (cur.Type == "" || cur.Type == ArgString) {
			cur.Type = hint.Type
		}
		if cur.Type == "" {
			cur.Type = ArgString
		}
		if cur.Description == "" && hint.Description != "" {
			cur.Description = hint.Description
		}
		out[field] = cur
	})
}

// DescribeInputs returns the sorted union of outcome InputSpecs for nodeName, or across all
// workflow nodes when nodeName is empty or not declared in cw.
func DescribeInputs(cw *CompiledWorkflow, nodeName string) []InputSpec {
	return describeInputs(cw, nodeName, func(d NodeDescription) []OutcomeDescription { return d.Outcomes })
}

// DescribeActionInputs is DescribeInputs for the actions.
func DescribeActionInputs(cw *CompiledWorkflow, nodeName string) []InputSpec {
	return describeInputs(cw, nodeName, func(d NodeDescription) []OutcomeDescription { return d.Actions })
}

func describeInputs(cw *CompiledWorkflow, nodeName string, reports func(NodeDescription) []OutcomeDescription) []InputSpec {
	if cw == nil {
		return nil
	}
	merged := map[string]InputSpec{}
	addNode := func(name string) {
		desc, err := DescribeNode(cw, name)
		if err != nil {
			return
		}
		for _, o := range reports(desc) {
			for _, in := range o.Inputs {
				cur, ok := merged[in.Field]
				if !ok {
					merged[in.Field] = in
					continue
				}
				if (cur.Type == "" || cur.Type == ArgString) && in.Type != "" {
					cur.Type = in.Type
				}
				if cur.Description == "" && in.Description != "" {
					cur.Description = in.Description
				}
				merged[in.Field] = cur
			}
		}
	}
	if _, ok := cw.Definition.Workflow.Nodes[nodeName]; ok {
		addNode(nodeName)
	} else {
		for _, n := range slices.Sorted(maps.Keys(cw.Definition.Workflow.Nodes)) {
			addNode(n)
		}
	}
	out := make([]InputSpec, 0, len(merged))
	for _, k := range slices.Sorted(maps.Keys(merged)) {
		out = append(out, merged[k])
	}
	return out
}

// EnvironmentNeeds collects the sorted, deduplicated secret env var names ("secret:X") and egress
// hostnames ("egress:host") declared by EffectSpecs of effects used in envName.
func EnvironmentNeeds(cw *CompiledWorkflow, envName string) (secrets []string, egress []string) {
	if cw == nil {
		return nil, nil
	}
	kinds := map[string]bool{}
	for _, r := range cw.Rules {
		if len(r.Environments) > 0 && !r.Environments[envName] {
			continue
		}
		for _, ef := range r.Do {
			kinds[ef.Kind] = true
		}
	}
	for _, ef := range cw.limitEffects {
		kinds[ef.Kind] = true
	}
	secSet, egSet := map[string]bool{}, map[string]bool{}
	add := func(list []string) {
		for _, need := range list {
			if k, ok := strings.CutPrefix(need, "secret:"); ok && k != "" {
				secSet[k] = true
			} else if h, ok := strings.CutPrefix(need, "egress:"); ok && h != "" {
				egSet[h] = true
			}
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		spec, ok := cw.EffectSpecs[kind]
		if !ok {
			continue
		}
		add(spec.Needs)
		if spec.NeedsFrom != nil {
			add(spec.NeedsFrom(cw.Definition, envName))
		}
	}
	return slices.Sorted(maps.Keys(secSet)), slices.Sorted(maps.Keys(egSet))
}
