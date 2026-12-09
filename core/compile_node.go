package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// nodeCtx is one workflow node being expanded into rules.
type nodeCtx struct {
	name string
	spec NodeSpec
	envs map[string]bool
}

// nodes compiles agent nodes in name order into flat start and outcome rules.
func (c *compiler) nodes() error {
	for _, name := range slices.Sorted(maps.Keys(c.def.Workflow.Nodes)) {
		if err := c.node(name); err != nil {
			return err
		}
	}
	return nil
}

func (c *compiler) node(name string) error {
	spec := c.def.Workflow.Nodes[name]
	n := nodeCtx{name: name, spec: spec}
	n.envs = toSet(c.def.Workflow.EffectiveEnvironments(spec, c.def.Factory.Environments))
	if err := c.checkNode(n); err != nil {
		return err
	}
	plan, err := c.nodePlan(name, spec)
	if err != nil {
		return err
	}
	agent, ok := c.def.Factory.Agents[spec.Agent]
	if !plan.Manual && !(ok && agent.Harness == HarnessHuman) {
		if err := c.startRules(n, plan); err != nil {
			return err
		}
	}
	return c.outcomes(n)
}

// checkNode validates the authored node fields that need no compilation.
func (c *compiler) checkNode(n nodeCtx) error {
	node := n.spec
	switch node.Output {
	case "", OutputReadOnly, OutputPushToSource, OutputPushToNewBranch, OutputCreatePR, OutputAsInstructed:
	default:
		return fmt.Errorf("node %q: invalid output mode %q", n.name, node.Output)
	}
	if IsolationRank(node.MinIsolation) == 0 {
		return fmt.Errorf("node %q: invalid min_isolation %q: want host, container or microvm", n.name, node.MinIsolation)
	}
	if node.Schedule != "" {
		if _, err := ParseSchedule(c.reg, node.Schedule, node.Timezone); err != nil {
			return fmt.Errorf("node %q: %w", n.name, err)
		}
	} else if node.Timezone != "" {
		if _, err := time.LoadLocation(node.Timezone); err != nil {
			return fmt.Errorf("node %q: invalid timezone %q: %w", n.name, node.Timezone, err)
		}
	}
	if node.Webhook != "" {
		if _, ok := c.def.Factory.Webhooks[node.Webhook]; !ok {
			return fmt.Errorf("node %q: unknown webhook %q", n.name, node.Webhook)
		}
	}
	for _, prev := range node.After {
		if _, ok := c.def.Workflow.Nodes[prev]; !ok {
			return fmt.Errorf("node %q: after references unknown node %q", n.name, prev)
		}
	}
	return nil
}

// withWhen narrows cond by the node's own `when` condition when it has one.
func withWhen(cond, when string) string {
	if strings.TrimSpace(when) == "" {
		return cond
	}
	return and(cond, when)
}

// coreTriggers are the triggers core types itself: `on`, `schedule`, `webhook` and `after`.
func coreTriggers(name string, node NodeSpec) []NodeTrigger {
	var out []NodeTrigger
	if len(node.On) > 0 {
		probe := map[string]any{}
		for k, v := range node.Filters {
			probe[k] = v
		}
		out = append(out, NodeTrigger{On: node.On, When: "", Probe: probe})
	}
	if node.Schedule != "" {
		out = append(out, NodeTrigger{Suffix: "schedule", On: []string{EventScheduleTick}, When: fmt.Sprintf(`event.node == %q`, name),
			Probe: map[string]any{"node": name, "schedule": node.Schedule}})
	}
	if node.Webhook != "" {
		out = append(out, NodeTrigger{Suffix: "webhook", On: []string{EventWebhook}, When: fmt.Sprintf("event.webhook == %q", node.Webhook),
			Probe: map[string]any{"webhook": node.Webhook}})
	}
	if len(node.After) > 0 {
		quoted := make([]string, len(node.After))
		for i, prev := range node.After {
			quoted[i] = fmt.Sprintf("%q", prev)
		}
		out = append(out, NodeTrigger{Suffix: "after", On: []string{EventRunFinished},
			When:  fmt.Sprintf(`event.node in [%s] && event.outcome != "failed" && event.outcome != "lost"`, strings.Join(quoted, ", ")),
			Probe: map[string]any{"node": node.After[0], "outcome": "done"}})
	}
	return out
}

// startRules adds the rules that start the node: core's triggers, then the domains' triggers.
func (c *compiler) startRules(n nodeCtx, plan NodePlan) error {
	node := n.spec
	args := map[string]any{"node": n.name, "output": string(node.Output)}
	maps.Copy(args, plan.StartArgs)
	startDo := []CompiledEffect{{Kind: EffectRunStart, Args: args}}
	seen := map[string]bool{}
	for _, t := range append(coreTriggers(n.name, node), plan.Triggers...) {
		if seen[t.Suffix] {
			return fmt.Errorf("node %q: start trigger %q declared twice", n.name, t.Suffix)
		}
		seen[t.Suffix] = true
		id := fmt.Sprintf("node:%s:start", n.name)
		what := "when"
		if t.Suffix != "" {
			id += ":" + t.Suffix
			what = t.Suffix + " when"
		}
		cond := node.When
		if t.When != "" {
			cond = withWhen(t.When, node.When)
		}
		prg, err := c.expr(cond)
		if err != nil {
			return fmt.Errorf("node %q %s: %w", n.name, what, err)
		}
		c.addRule(CompiledRule{
			ID:           id,
			Environments: n.envs,
			On:           toSet(t.On),
			Filters:      node.Filters,
			WhenSource:   cond,
			WhenProg:     prg,
			Do:           startDo,
			Probe:        t.Probe,
		}, true)
	}
	return nil
}

// outcomes adds one rule per declared outcome, plus a rule for the else outcome it falls back to.
func (c *compiler) outcomes(n nodeCtx) error {
	for _, outcome := range slices.Sorted(maps.Keys(n.spec.Outcomes)) {
		spec := n.spec.Outcomes[outcome]
		if err := checkElseCycle(n.name, outcome, n.spec.Outcomes); err != nil {
			return err
		}
		base := fmt.Sprintf(`event.node == %q && event.outcome == %q && (event.launch_stage == "" || task.stage == event.launch_stage)`, n.name, outcome)
		id := fmt.Sprintf("node:%s:outcome:%s", n.name, outcome)
		if spec.If == "" {
			if err := c.outcomeRule(n, outcome, id, base, spec.Do, "", ""); err != nil {
				return err
			}
			continue
		}
		if err := c.outcomeRule(n, outcome, id, and(base, spec.If), spec.Do, " if", ""); err != nil {
			return err
		}
		if spec.Else == "" {
			continue
		}
		elseDo := n.spec.Outcomes[spec.Else].Do // existence checked by checkElseCycle
		elseCond := fmt.Sprintf("(%s) && !(%s)", base, spec.If)
		if err := c.outcomeRule(n, outcome, id+":else:"+spec.Else, elseCond, elseDo, " else", " else effects"); err != nil {
			return err
		}
	}
	return nil
}

// outcomeRule compiles one outcome rule; exprWhat and effWhat label the errors of the condition and the effects.
func (c *compiler) outcomeRule(n nodeCtx, outcome, id, cond string, do []map[string]any, exprWhat, effWhat string) error {
	prg, err := c.expr(cond)
	if err != nil {
		return fmt.Errorf("node %q outcome %q%s: %w", n.name, outcome, exprWhat, err)
	}
	effects, err := compileEffects(do)
	if err != nil {
		return fmt.Errorf("node %q outcome %q%s: %w", n.name, outcome, effWhat, err)
	}
	c.addRule(CompiledRule{
		ID:           id,
		Environments: n.envs,
		On:           map[string]bool{EventRunFinished: true},
		WhenSource:   cond,
		WhenProg:     prg,
		Do:           effects,
	}, true)
	return nil
}

func checkElseCycle(nodeName, start string, outcomes map[string]OutcomeSpec) error {
	seen := map[string]bool{start: true}
	cur := outcomes[start].Else
	for cur != "" {
		if seen[cur] {
			return fmt.Errorf("node %q outcome %q has cyclic else chain via %q", nodeName, start, cur)
		}
		seen[cur] = true
		next, ok := outcomes[cur]
		if !ok {
			return fmt.Errorf("node %q outcome %q else references unknown outcome %q", nodeName, start, cur)
		}
		cur = next.Else
	}
	return nil
}
