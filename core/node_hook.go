package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// NodeHook is the per-node part of a Domain. Compile calls it once for every workflow node, after
// the node's own keys passed core's checks.
type NodeHook func(def Definition, name string, node NodeSpec) (NodePlan, error)

// NodePlan is what one domain contributes to the compiled form of one node.
type NodePlan struct {
	// Triggers become start rules next to the node's own `on` and `after` triggers.
	Triggers []NodeTrigger
	// StartArgs are merged into the run.start args of every start rule. Two domains must not set one key.
	StartArgs map[string]any
	// Manual drops every start rule of the node: it is started by hand only.
	Manual bool
	owners []string // the domain of each trigger, set by Compile when it merges the domains' plans
}

// NodeTrigger is one start rule of a node. Its id is node:<node>:start:<Suffix>.
type NodeTrigger struct {
	Suffix string
	On     []string
	// When is a CEL condition. Compile ANDs the node's own `when` after it.
	When string
	// Probe is the event data that satisfies When; NodeProbeEvents builds a wake event from it. It
	// also publishes the trigger's settings (schedule, timezone, webhook) as CompiledTrigger.Data.
	Probe map[string]any
	// Taskless means the trigger starts runs without a task (a schedule, a webhook).
	Taskless bool
}

// domains returns the registered domains in name order; it is empty without a registry.
func (c *compiler) domains() []Domain {
	if c.reg == nil {
		return nil
	}
	return c.reg.sortedDomains()
}

// checkClaimed rejects the first key of cfg that no domain claims, and lists the claimed keys.
func checkClaimed(where, what string, cfg map[string]any, claims func(Domain) []string, domains []Domain) error {
	claimed := map[string]bool{}
	for _, d := range domains {
		for _, k := range claims(d) {
			claimed[k] = true
		}
	}
	for _, k := range slices.Sorted(maps.Keys(cfg)) {
		if !claimed[k] {
			list := strings.Join(slices.Sorted(maps.Keys(claimed)), ", ")
			if list == "" {
				list = "none"
			}
			return fmt.Errorf("%s: unknown %s %q (keys claimed by a domain: %s)", where, what, k, list)
		}
	}
	return nil
}

// sections rejects top-level factory.yaml keys that neither core nor a domain owns.
func (c *compiler) sections() error {
	return checkClaimed("factory.yaml", "top-level key", c.def.Factory.Config,
		func(d Domain) []string { return d.Sections }, c.domains())
}

// nodePlan runs every domain's Node hook for one node and merges the plans.
func (c *compiler) nodePlan(name string, spec NodeSpec) (NodePlan, error) {
	if err := checkClaimed(fmt.Sprintf("node %q", name), "key", spec.Config,
		func(d Domain) []string { return d.NodeKeys }, c.domains()); err != nil {
		return NodePlan{}, err
	}
	var plan NodePlan
	setBy := map[string]string{"node": "core"} // the run.start arg core sets itself
	for _, d := range c.domains() {
		if d.Node == nil {
			continue
		}
		p, err := d.Node(c.def, name, spec)
		if err != nil {
			return NodePlan{}, fmt.Errorf("node %q: %w", name, err)
		}
		plan.Manual = plan.Manual || p.Manual
		plan.Triggers = append(plan.Triggers, p.Triggers...)
		for range p.Triggers {
			plan.owners = append(plan.owners, d.Name)
		}
		for _, k := range slices.Sorted(maps.Keys(p.StartArgs)) {
			if owner, dup := setBy[k]; dup {
				return NodePlan{}, fmt.Errorf("node %q: run.start arg %q set by domain %q and by %q", name, k, d.Name, owner)
			}
			setBy[k] = d.Name
			if plan.StartArgs == nil {
				plan.StartArgs = map[string]any{}
			}
			plan.StartArgs[k] = p.StartArgs[k]
		}
	}
	return plan, nil
}
