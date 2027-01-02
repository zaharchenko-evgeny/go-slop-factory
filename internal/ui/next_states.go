package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// NextTransition describes one possible next stage or node transition from a stage.
type NextTransition struct {
	Kind      string `json:"kind"` // "outcome", "evidence", "rule", "after", "wait"
	Trigger   string `json:"trigger"`
	Target    string `json:"target,omitempty"`
	Condition string `json:"condition,omitempty"`
	Node      string `json:"node,omitempty"`
	RuleID    string `json:"rule_id,omitempty"`
}

// StageNextStates returns the possible transitions leaving stage (scoped to env when non-empty).
func StageNextStates(cw *core.CompiledWorkflow, stage, env string) []NextTransition {
	if cw == nil || stage == "" {
		return nil
	}
	var out []NextTransition
	st, hasStage := cw.Stages[stage]
	if hasStage && st.Kind == core.StageWaiting && st.WaitSource != "" {
		out = append(out, NextTransition{Kind: "wait", Trigger: "wait", Condition: st.WaitSource})
	}
	if hasStage && st.Kind == core.StageWorking {
		out = append(out, nodeOutcomeTransitions(cw, stage, st, env)...)
		if st.NextOnEvidence != "" {
			out = append(out, NextTransition{
				Kind: "evidence", Trigger: "evidence", Target: st.NextOnEvidence,
				Condition: st.EvidenceSource, Node: st.OwnerNode,
			})
		}
		out = append(out, afterTransitions(cw, stage, st, env)...)
	}
	out = append(out, ruleTransitions(cw, stage, env)...)
	return out
}

func stageNodes(cw *core.CompiledWorkflow, stage string, st core.CompiledStage, env string) []string {
	seen := map[string]bool{}
	var nodes []string
	if st.OwnerNode != "" {
		if n, ok := cw.Definition.Workflow.Nodes[st.OwnerNode]; ok && nodeAppliesEnv(cw, n, env) {
			seen[st.OwnerNode] = true
			nodes = append(nodes, st.OwnerNode)
		}
	}
	for _, name := range sortedKeys(cw.Definition.Workflow.Nodes) {
		if seen[name] {
			continue
		}
		n := cw.Definition.Workflow.Nodes[name]
		if !nodeAppliesEnv(cw, n, env) {
			continue
		}
		if whenMatchesStage(n.When, stage) {
			seen[name] = true
			nodes = append(nodes, name)
		}
	}
	return nodes
}

func nodeAppliesEnv(cw *core.CompiledWorkflow, n core.NodeSpec, env string) bool {
	if env == "" {
		return true
	}
	return slices.Contains(cw.Definition.Workflow.EffectiveEnvironments(n, cw.Definition.Factory.Environments), env)
}

func nodeOutcomeTransitions(cw *core.CompiledWorkflow, stage string, st core.CompiledStage, env string) []NextTransition {
	nodes := stageNodes(cw, stage, st, env)
	var out []NextTransition
	seenKey := map[string]bool{}
	for _, nodeName := range nodes {
		n := cw.Definition.Workflow.Nodes[nodeName]
		byTarget := map[string][]string{}
		for _, oc := range sortedKeys(n.Outcomes) {
			targets := stageSets(n.Outcomes[oc].Do)
			for _, target := range targets {
				byTarget[target] = append(byTarget[target], oc)
			}
		}
		for _, target := range sortedKeys(byTarget) {
			trig := strings.Join(byTarget[target], ", ")
			key := target + "|" + trig
			if seenKey[key] {
				continue
			}
			seenKey[key] = true
			out = append(out, NextTransition{
				Kind: "outcome", Trigger: trig, Target: target, Node: nodeName,
			})
		}
	}
	return out
}

func afterTransitions(cw *core.CompiledWorkflow, stage string, st core.CompiledStage, env string) []NextTransition {
	nodes := stageNodes(cw, stage, st, env)
	var out []NextTransition
	seen := map[string]bool{}
	for _, t := range cw.Triggers {
		if len(t.Upstream) == 0 {
			continue
		}
		if env != "" && len(t.Environments) > 0 && !slices.Contains(t.Environments, env) {
			continue
		}
		for _, up := range t.Upstream {
			if !slices.Contains(nodes, up) {
				continue
			}
			trig := "after:" + up
			if oc, ok := t.Data["outcome"].(string); ok && oc != "" {
				trig += "(" + oc + ")"
			}
			key := trig + "->" + t.Node
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, NextTransition{
				Kind: "after", Trigger: trig, Target: "node:" + t.Node, Node: t.Node,
			})
		}
	}
	return out
}

func ruleTransitions(cw *core.CompiledWorkflow, stage, env string) []NextTransition {
	var out []NextTransition
	for _, r := range cw.Rules {
		if !r.Authored {
			continue
		}
		if env != "" && len(r.Environments) > 0 && !r.Environments[env] {
			continue
		}
		if !whenMatchesStage(r.WhenSource, stage) {
			continue
		}
		targets := compiledRuleTargets(r.Do)
		if len(targets) == 0 {
			continue
		}
		events := sortedKeys(r.On)
		trig := strings.Join(events, ", ")
		if trig == "" {
			trig = r.ID
		}
		for _, target := range targets {
			if target == stage {
				continue
			}
			out = append(out, NextTransition{
				Kind: "rule", Trigger: trig, Target: target,
				Condition: r.WhenSource, RuleID: r.ID,
			})
		}
	}
	return out
}

func compiledRuleTargets(effects []core.CompiledEffect) []string {
	var out []string
	for _, eff := range effects {
		switch eff.Kind {
		case core.EffectStageSet:
			if v, ok := eff.Args["value"].(string); ok && v != "" && !slices.Contains(out, v) {
				out = append(out, v)
			}
		case core.EffectRunStart:
			if v, ok := eff.Args["node"].(string); ok && v != "" {
				label := "node:" + v
				if !slices.Contains(out, label) {
					out = append(out, label)
				}
			}
		}
	}
	return out
}

// whenMatchesStage checks if a CEL when clause explicitly targets stage.
func whenMatchesStage(when, stage string) bool {
	if when == "" || stage == "" || !strings.Contains(when, "task.stage") {
		return false
	}
	dq := fmt.Sprintf("%q", stage)
	sq := "'" + stage + "'"
	if strings.Contains(when, "task.stage != "+dq) || strings.Contains(when, "task.stage != "+sq) {
		return false
	}
	return strings.Contains(when, dq) || strings.Contains(when, sq)
}
