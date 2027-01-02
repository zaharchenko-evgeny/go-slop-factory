package ui

import (
	"maps"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// BuildFactoryInfo summarizes a compiled factory definition without network or journal I/O.
func BuildFactoryInfo(cw *core.CompiledWorkflow) FactoryInfo {
	def := cw.Definition
	info := FactoryInfo{
		Name:         def.Factory.Name,
		Description:  def.Factory.Description,
		Surface:      def.Factory.Surface,
		Owner:        def.Factory.Owner,
		Environments: []EnvInfo{},
		Stages:       []StageInfo{},
	}
	for _, name := range sortedKeys(def.Factory.Environments) {
		e := def.Factory.Environments[name]
		env := EnvInfo{
			Name:    name,
			Tracker: e.Tracker,
			VCS:     e.VCS,
			Repos:   []string{},
		}
		if rt, err := runtimekit.EnvironmentRuntime(e); err == nil {
			env.Description = rt.Description
		}
		if len(e.Scope) > 0 {
			env.Scope = maps.Clone(e.Scope)
		}
		for _, r := range e.Repos {
			env.Repos = append(env.Repos, r.Name)
		}
		if wrs := e.WriteRepos(); len(wrs) > 0 {
			env.WriteRepo = wrs[0].Name
			env.WriteRepos = make([]string, len(wrs))
			for i, wr := range wrs {
				env.WriteRepos[i] = wr.Name
			}
		}
		info.Environments = append(info.Environments, env)
	}
	for _, name := range sortedKeys(cw.Stages) {
		st := cw.Stages[name]
		info.Stages = append(info.Stages, StageInfo{
			Name:           st.Name,
			Kind:           string(st.Kind),
			Owner:          st.OwnerNode,
			TimeoutMinutes: st.Timeout.Minutes(),
			Wait:           st.WaitSource,
			NextStates:     StageNextStates(cw, st.Name, ""),
		})
	}
	info.Workflow = workflowInfo(def, cw)
	return info
}

func nodeTriggerSummary(cw *core.CompiledWorkflow, nodeName string) (on, after []string) {
	seenOn := map[string]bool{}
	seenAfter := map[string]bool{}
	for _, tr := range cw.TriggersOf(nodeName) {
		for _, k := range tr.Kinds {
			if !seenOn[k] {
				seenOn[k] = true
				on = append(on, k)
			}
		}
		for _, u := range tr.Upstream {
			if !seenAfter[u] {
				seenAfter[u] = true
				after = append(after, u)
			}
		}
	}
	return nonNil(on), after
}

func workflowInfo(def core.Definition, cw *core.CompiledWorkflow) WorkflowInfo {
	rk := runtimekit.Config(def)
	wf := WorkflowInfo{Nodes: []NodeInfo{}, Rules: []RuleInfo{}, Edges: []Edge{}}
	for _, name := range sortedKeys(def.Workflow.Nodes) {
		n := def.Workflow.Nodes[name]
		on, after := nodeTriggerSummary(cw, name)
		wf.Nodes = append(wf.Nodes, NodeInfo{
			Name:         name,
			Agent:        n.Agent,
			Human:        rk.IsHuman(n.Agent),
			Environments: nonNil(def.Workflow.EffectiveEnvironments(n, def.Factory.Environments)),
			On:           on,
			After:        after,
			When:         n.When,
			Output:       string(vcs.NodeOutput(n)),
			Outcomes:     nonNil(sortedKeys(n.Outcomes)),
			Actions:      sortedKeys(n.Actions),
		})
		for _, oc := range sortedKeys(n.Outcomes) {
			for _, to := range stageSets(n.Outcomes[oc].Do) {
				wf.Edges = append(wf.Edges, Edge{From: name, To: to, Kind: "sets", Label: oc})
			}
		}
	}
	for _, r := range def.Workflow.Rules {
		on, _ := nodeTriggerSummary(cw, core.RuleSitePrefix+r.ID)
		wf.Rules = append(wf.Rules, RuleInfo{ID: r.ID, On: on, When: r.When, Environments: r.Environments})
		for _, to := range stageSets(r.Do) {
			wf.Edges = append(wf.Edges, Edge{From: r.ID, To: to, Kind: "sets", Label: "rule"})
		}
	}
	for _, name := range sortedKeys(cw.Stages) {
		st := cw.Stages[name]
		if st.Kind == core.StageWorking {
			wf.Edges = append(wf.Edges, Edge{From: name, To: st.OwnerNode, Kind: "owns"})
			if st.NextOnEvidence != "" {
				wf.Edges = append(wf.Edges, Edge{From: name, To: st.NextOnEvidence, Kind: "sets", Label: "evidence"})
			}
		}
	}
	return wf
}

// stageSets lists target stages of `stage.set` entries in an authored do-list.
func stageSets(do []map[string]any) []string {
	var out []string
	for _, item := range do {
		if v, ok := item[core.EffectStageSet].(string); ok {
			out = append(out, v)
		}
	}
	return out
}
