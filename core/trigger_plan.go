package core

import (
	"maps"
	"slices"
	"strings"
)

// RuleSitePrefix starts the Node of a trigger that belongs to a workflow rule: "rule:<id>".
const RuleSitePrefix = "rule:"

// CompiledTrigger is one way a node starts, or one event list of a workflow rule: the trigger plan
// that every consumer (placement, deploy, begin, tick, cron) reads instead of the raw node keys.
type CompiledTrigger struct {
	// Node is the node name, or "rule:<id>" for a workflow rule.
	Node string
	// Suffix names the trigger within its node: "" for `on:`, TriggerAfter, or the domain's suffix.
	Suffix string
	// Kinds are the event kinds that fire it, in the order they were written.
	Kinds []string
	// Domain declared the trigger ("" for core's `on:` and `after:`).
	Domain string
	// Data is the trigger's settings and the event data that satisfies it: the node's filters for
	// `on:`, the node and outcome for `after:`, the schedule and timezone, the webhook name.
	Data map[string]any
	// Filters are the node's filters; every start rule of the node applies them.
	Filters map[string]string
	// Upstream lists the nodes an `after:` trigger waits for.
	Upstream []string
	// Taskless means the trigger starts runs without a task: every kind is taskless, or the domain says so.
	Taskless bool
	// Environments are the environments the trigger applies to, in name order.
	Environments []string
	// Manual means the node is started by hand only (a human node): no start rule carries the
	// trigger, but a surface that hosts human tasks may still fire it.
	Manual bool
	// RuleID is the compiled rule that carries the trigger ("" for a manual node's).
	RuleID string
}

// IsRule reports whether the trigger is the event list of a workflow rule, not a node start.
func (t CompiledTrigger) IsRule() bool { return strings.HasPrefix(t.Node, RuleSitePrefix) }

// compiledTrigger publishes the start trigger t of node n as part of the trigger plan.
func (c *compiler) compiledTrigger(n nodeCtx, t startTrigger, ruleID string) CompiledTrigger {
	taskless := t.Taskless
	if !taskless && len(t.On) > 0 {
		taskless = true
		for _, k := range t.On {
			if s, ok := c.cw.EventSpec(k); !ok || !s.Taskless {
				taskless = false
				break
			}
		}
	}
	return CompiledTrigger{Node: n.name, Suffix: t.Suffix, Kinds: slices.Clone(t.On), Domain: t.domain,
		Data: maps.Clone(t.Probe), Filters: n.spec.Filters, Upstream: t.upstream, Taskless: taskless,
		Environments: c.environments(n.envs), Manual: ruleID == "", RuleID: ruleID}
}

// TriggersOf returns the triggers of a node, or of a workflow rule ("rule:<id>"), in plan order.
func (cw *CompiledWorkflow) TriggersOf(owner string) []CompiledTrigger {
	var out []CompiledTrigger
	for _, t := range cw.Triggers {
		if t.Node == owner {
			out = append(out, t)
		}
	}
	return out
}

// environments lists the environments of a rule or trigger, all of the factory's when it names none.
func (c *compiler) environments(named map[string]bool) []string {
	if len(named) > 0 {
		return slices.Sorted(maps.Keys(named))
	}
	return slices.Sorted(maps.Keys(c.def.Factory.Environments))
}

// NodeTaskless reports whether a run of the node can start without a task: some trigger is taskless.
func (cw *CompiledWorkflow) NodeTaskless(node string) bool {
	for _, t := range cw.TriggersOf(node) {
		if t.Taskless {
			return true
		}
	}
	return false
}

// NodeProbeKinds lists the kinds a manual probe of the node sends for a task: the kinds of its
// triggers that a task's facts can raise. A taskless kind and the run report of an `after:` have no
// task to probe.
func (cw *CompiledWorkflow) NodeProbeKinds(node string) []string {
	var out []string
	for _, t := range cw.TriggersOf(node) {
		if len(t.Upstream) > 0 {
			continue
		}
		for _, k := range t.Kinds {
			if s, _ := cw.EventSpec(k); !s.Taskless && !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	return out
}

// SortedKinds returns the distinct kinds of t in name order.
func (t CompiledTrigger) SortedKinds() []string {
	return slices.Compact(slices.Sorted(slices.Values(t.Kinds)))
}
