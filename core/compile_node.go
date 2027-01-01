package core

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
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
	triggers := startTriggers(spec, plan)
	if plan.Manual {
		for _, t := range triggers {
			c.cw.Triggers = append(c.cw.Triggers, c.compiledTrigger(n, t, ""))
		}
	} else if err := c.startRules(n, triggers, plan.StartArgs); err != nil {
		return err
	}
	if err := c.outcomes(n); err != nil {
		return err
	}
	return c.actions(n)
}

// checkNode validates the authored node fields that need no compilation.
func (c *compiler) checkNode(n nodeCtx) error {
	node := n.spec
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

// startTrigger is one start trigger of a node with the domain that declared it ("" for core's).
type startTrigger struct {
	NodeTrigger
	domain   string
	upstream []string
}

// TriggerAfter is the suffix of core's `after:` start trigger.
const TriggerAfter = "after"

// coreTriggers are the triggers core types itself: `on` and `after`.
func coreTriggers(node NodeSpec) []startTrigger {
	var out []startTrigger
	if len(node.On) > 0 {
		probe := map[string]any{}
		for k, v := range node.Filters {
			probe[k] = v
		}
		out = append(out, startTrigger{NodeTrigger: NodeTrigger{On: node.On, When: "", Probe: probe}})
	}
	if len(node.After) > 0 {
		quoted := make([]string, len(node.After))
		for i, prev := range node.After {
			quoted[i] = fmt.Sprintf("%q", prev)
		}
		out = append(out, startTrigger{NodeTrigger: NodeTrigger{Suffix: TriggerAfter, On: []string{EventRunFinished},
			When:     fmt.Sprintf(`event.node in [%s] && event.outcome != "failed" && event.outcome != "lost"`, strings.Join(quoted, ", ")),
			Probe:    map[string]any{"node": node.After[0], "outcome": "done"},
			Taskless: true}, upstream: slices.Clone(node.After)})
	}
	return out
}

// startTriggers lists the triggers of a node: core's first, then the domains'.
func startTriggers(node NodeSpec, plan NodePlan) []startTrigger {
	out := coreTriggers(node)
	for i, t := range plan.Triggers {
		out = append(out, startTrigger{NodeTrigger: t, domain: plan.owners[i]})
	}
	return out
}

// startRules adds the rules that start the node and publishes the triggers that carry them.
func (c *compiler) startRules(n nodeCtx, triggers []startTrigger, startArgs map[string]any) error {
	node := n.spec
	args := map[string]any{"node": n.name}
	maps.Copy(args, startArgs)
	startDo := []CompiledEffect{{Kind: EffectRunStart, Args: args}}
	seen := map[string]bool{}
	for _, t := range triggers {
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
			Node:         n.name,
		})
		c.cw.Triggers = append(c.cw.Triggers, c.compiledTrigger(n, t, id))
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
		base := reportCond(n.name, "outcome", outcome)
		id := fmt.Sprintf("node:%s:outcome:%s", n.name, outcome)
		what := fmt.Sprintf("outcome %q", outcome)
		if spec.If == "" {
			if err := c.reportRule(n, EventRunFinished, what, id, base, spec.Do, "", ""); err != nil {
				return err
			}
			continue
		}
		if err := c.reportRule(n, EventRunFinished, what, id, and(base, spec.If), spec.Do, " if", ""); err != nil {
			return err
		}
		if spec.Else == "" {
			continue
		}
		elseDo := n.spec.Outcomes[spec.Else].Do // existence checked by checkElseCycle
		elseCond := fmt.Sprintf("(%s) && !(%s)", base, spec.If)
		if err := c.reportRule(n, EventRunFinished, what, id+":else:"+spec.Else, elseCond, elseDo, " else", " else effects"); err != nil {
			return err
		}
	}
	return nil
}

// reportCond matches what an agent of node reports under the event key field, unless the task left the
// stage the run launched in.
func reportCond(node, field, name string) string {
	return fmt.Sprintf(`event.node == %q && event.%s == %q && (event.launch_stage == "" || task.stage == event.launch_stage)`, node, field, name)
}

var actionName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,50}$`)

// actions adds one rule per declared action.
func (c *compiler) actions(n nodeCtx) error {
	for _, action := range slices.Sorted(maps.Keys(n.spec.Actions)) {
		spec := n.spec.Actions[action]
		if !actionName.MatchString(action) {
			return fmt.Errorf("node %q: the action %q becomes a tool of the agent: use at most 50 letters, digits, - and _", n.name, action)
		}
		if _, dup := n.spec.Outcomes[action]; dup {
			return fmt.Errorf("node %q: %q is both an outcome and an action", n.name, action)
		}
		if err := checkActionEffects(spec.Do); err != nil {
			return fmt.Errorf("node %q action %q: %w", n.name, action, err)
		}
		cond := reportCond(n.name, "action", action)
		if spec.If != "" {
			cond = and(cond, spec.If)
		}
		id := fmt.Sprintf("node:%s:action:%s", n.name, action)
		if err := c.reportRule(n, EventRunAction, fmt.Sprintf("action %q", action), id, cond, spec.Do, "", ""); err != nil {
			return err
		}
	}
	return nil
}

// checkActionEffects rejects the effects that would end the work of the agent that calls the action.
func checkActionEffects(do []map[string]any) error {
	effects, err := compileEffects(do)
	if err != nil {
		return err
	}
	if len(effects) == 0 {
		return errors.New("declare its effects in do")
	}
	for _, ef := range effects {
		switch {
		case movesTask(ef):
			return fmt.Errorf("%s ends the step: declare an outcome for it", ef.Kind)
		case ef.Kind == EffectRunStart || ef.Kind == EffectRunCancel:
			return fmt.Errorf("an action cannot use %s: the agent is still working", ef.Kind)
		}
	}
	return nil
}

func movesTask(ef CompiledEffect) bool {
	return ef.Kind == EffectStageSet && (ef.Target == "" || ef.Target == "task")
}

// reportRule compiles the rule of one outcome or action, which what names in errors; exprWhat and
// effWhat label the errors of the condition and the effects.
func (c *compiler) reportRule(n nodeCtx, event, what, id, cond string, do []map[string]any, exprWhat, effWhat string) error {
	prg, err := c.expr(cond)
	if err != nil {
		return fmt.Errorf("node %q %s%s: %w", n.name, what, exprWhat, err)
	}
	effects, err := compileEffects(do)
	if err != nil {
		return fmt.Errorf("node %q %s%s: %w", n.name, what, effWhat, err)
	}
	c.addRule(CompiledRule{
		ID:           id,
		Environments: n.envs,
		On:           map[string]bool{event: true},
		WhenSource:   cond,
		WhenProg:     prg,
		Do:           effects,
		Node:         n.name,
	})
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
