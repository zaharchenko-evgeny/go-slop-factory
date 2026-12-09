package core

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// EventSpec declares one event kind a plugin emits or derives. Kind may end in ".*" to declare a
// family of kinds that a hosting surface passes through (for example "pull_request.*").
type EventSpec struct {
	Kind        string
	Description string
	// Data maps the event's data keys to a short description of their values.
	Data map[string]string
	// Filters are the node `filters:` keys that make sense on this kind. A data key is a filter too.
	Filters []string
	// Pollable means the kind can be discovered by probing a task's fresh facts. Kinds in a domain's
	// ProbeKinds or WaitWakeEvents are pollable too.
	Pollable bool
}

// coreEvents are the kinds the kernel emits or derives itself.
func coreEvents() []EventSpec {
	return []EventSpec{
		{Kind: EventStageChanged, Description: "a task moved to another stage", Data: map[string]string{"stage": "the new stage"}},
		{Kind: EventRunFinished, Description: "an agent run finished", Data: map[string]string{
			"node": "node of the run", "outcome": "reported outcome", "run_id": "run id", "launch_stage": "stage the run started in", "run_state": "final run state"}},
		{Kind: EventRunLost, Description: "an agent run vanished without an outcome", Data: map[string]string{"node": "node of the run", "run_id": "run id"}},
		{Kind: EventScheduleTick, Description: "a schedule fired or a reconcile pass looked at the task", Data: map[string]string{"node": "node whose schedule fired", "schedule": "the schedule expression"}},
		{Kind: EventManual, Description: "a person started the node by hand"},
	}
}

// eventSpecs collects the declared event kinds: the kernel's, then every domain's.
func (r *Registry) eventSpecs(def Definition) map[string]EventSpec {
	out := map[string]EventSpec{}
	for _, s := range coreEvents() {
		out[s.Kind] = s
	}
	for _, d := range r.sortedDomains() {
		for _, s := range d.Events {
			out[s.Kind] = s
		}
		if d.EventsFrom != nil {
			for _, s := range d.EventsFrom(def) {
				out[s.Kind] = s
			}
		}
	}
	return out
}

// EventSpec returns the declaration of kind, matching a family declared as "prefix.*".
func (cw *CompiledWorkflow) EventSpec(kind string) (EventSpec, bool) {
	if s, ok := cw.EventSpecs[kind]; ok {
		return s, true
	}
	for _, k := range slices.Sorted(maps.Keys(cw.EventSpecs)) {
		if p, ok := strings.CutSuffix(k, "*"); ok && strings.HasSuffix(p, ".") && strings.HasPrefix(kind, p) {
			return cw.EventSpecs[k], true
		}
	}
	return EventSpec{}, false
}

// Pollable reports whether kind can be discovered by probing a task's fresh facts.
func (cw *CompiledWorkflow) Pollable(kind string) bool {
	if s, ok := cw.EventSpec(kind); ok && s.Pollable {
		return true
	}
	return slices.Contains(cw.ProbeKinds, kind) || slices.Contains(cw.WaitWakeEvents, kind)
}

// checkEvents rejects an `on:` kind that no domain declares and a node filter key that no event lists.
func (c *compiler) checkEvents() error {
	if c.reg == nil {
		return nil
	}
	var errs []error
	for i, rr := range c.def.Workflow.Rules {
		id := rr.ID
		if id == "" {
			id = fmt.Sprintf("rule-%d", i+1)
		}
		errs = append(errs, c.checkKinds(fmt.Sprintf("rule %q", id), rr.On)...)
	}
	for _, name := range slices.Sorted(maps.Keys(c.def.Workflow.Nodes)) {
		node := c.def.Workflow.Nodes[name]
		what := fmt.Sprintf("node %q", name)
		errs = append(errs, c.checkKinds(what, node.On)...)
		errs = append(errs, c.checkFilters(what, node)...)
	}
	return errors.Join(errs...)
}

func (c *compiler) checkKinds(what string, kinds []string) []error {
	var errs []error
	for _, k := range kinds {
		if _, ok := c.cw.EventSpec(k); !ok {
			errs = append(errs, fmt.Errorf("%s: unknown event %q in on:%s", what, k, c.suggestKind(k)))
		}
	}
	return errs
}

// checkFilters accepts a filter key that some declared event lists or that is a data key of one of the node's own kinds.
func (c *compiler) checkFilters(what string, node NodeSpec) []error {
	known := map[string]bool{}
	for _, s := range c.cw.EventSpecs {
		for _, f := range s.Filters {
			known[f] = true
		}
	}
	for _, k := range node.On {
		if s, ok := c.cw.EventSpec(k); ok {
			for d := range s.Data {
				known[d] = true
			}
		}
	}
	var errs []error
	for _, k := range slices.Sorted(maps.Keys(node.Filters)) {
		if !known[k] {
			errs = append(errs, fmt.Errorf("%s: unknown filter %q (declared filter keys: %s)", what, k, strings.Join(slices.Sorted(maps.Keys(known)), ", ")))
		}
	}
	return errs
}

// suggestKind names the closest declared event kind.
func (c *compiler) suggestKind(kind string) string {
	return suggestName(kind, slices.Sorted(maps.Keys(c.cw.EventSpecs)))
}

// suggestName names the closest of the sorted declared names, or lists them all when none is close.
func suggestName(name string, declared []string) string {
	best, bestDist := "", len(name)/3+2
	for _, k := range declared {
		if d := editDistance(name, k); d < bestDist {
			best, bestDist = k, d
		}
	}
	if best != "" {
		return fmt.Sprintf(" (did you mean %q?)", best)
	}
	return fmt.Sprintf(" (declared kinds: %s)", strings.Join(declared, ", "))
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
