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
	if agent, ok := c.def.Factory.Agents[spec.Agent]; !(ok && agent.Harness == HarnessHuman) {
		if err := c.startRules(n); err != nil {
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

// startRules adds the rules that start the node: its triggers, schedule, webhook and `after` edges.
func (c *compiler) startRules(n nodeCtx) error {
	node := n.spec
	startDo := []CompiledEffect{{
		Kind: EffectRunStart,
		Args: map[string]any{"node": n.name, "output": string(node.Output)},
	}}
	start := func(suffix, what string, on map[string]bool, cond string) error {
		prg, err := c.expr(cond)
		if err != nil {
			return fmt.Errorf("node %q %s: %w", n.name, what, err)
		}
		c.addRule(CompiledRule{
			ID:           fmt.Sprintf("node:%s:start%s", n.name, suffix),
			Environments: n.envs,
			On:           on,
			Filters:      node.Filters,
			WhenSource:   cond,
			WhenProg:     prg,
			Do:           startDo,
		}, true)
		return nil
	}
	if len(node.On) > 0 {
		if err := start("", "when", toSet(node.On), node.When); err != nil {
			return err
		}
	}
	if node.Schedule != "" {
		cond := withWhen(fmt.Sprintf(`event.node == %q`, n.name), node.When)
		if err := start(":schedule", "schedule when", map[string]bool{EventScheduleTick: true}, cond); err != nil {
			return err
		}
	}
	if node.Webhook != "" {
		cond := withWhen(fmt.Sprintf("event.webhook == %q", node.Webhook), node.When)
		if err := start(":webhook", "webhook when", map[string]bool{EventWebhook: true}, cond); err != nil {
			return err
		}
	}
	if len(node.After) > 0 {
		quoted := make([]string, len(node.After))
		for i, prev := range node.After {
			quoted[i] = fmt.Sprintf("%q", prev)
		}
		cond := withWhen(fmt.Sprintf(`event.node in [%s] && event.outcome != "failed" && event.outcome != "lost"`, strings.Join(quoted, ", ")), node.When)
		return start(":after", "after when", map[string]bool{EventRunFinished: true}, cond)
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
