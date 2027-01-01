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
	// Pollable means the kind can be discovered by probing a task's fresh facts.
	Pollable bool
	// Probed means every periodic probe pass sends the kind for every task. It implies Pollable.
	Probed bool
	// WakesWaiting means the kind is sent to a waiting stage whose wait condition became true. It implies Pollable.
	WakesWaiting bool
	// Taskless means the event carries no task: it creates new work (a webhook, a schedule). A
	// probe needs a task, so a taskless kind is never pollable.
	Taskless bool
}

// DataApplied is the run.finished data key that marks a run whose `factory outcome` already applied
// the outcome's effects. The reporter does not know which outcome that was.
const DataApplied = "applied"

func outcomeApplied(ev Event) bool {
	applied, _ := ev.Data[DataApplied].(bool)
	return applied && ev.Kind == EventRunFinished
}

// DomainCore owns the events the kernel emits or derives itself (EventOwner).
const DomainCore = "core"

// coreEvents are the kinds the kernel emits or derives itself.
func coreEvents() []EventSpec {
	return []EventSpec{
		{Kind: EventStageChanged, Description: "a task moved to another stage", Probed: true, Data: map[string]string{"stage": "the new stage"}},
		{Kind: EventRunFinished, Description: "an agent run finished", Data: map[string]string{
			"node": "node of the run", "outcome": "reported outcome", "run_id": "run id", "launch_stage": "stage the run started in", "run_state": "final run state",
			DataApplied:  "true when the run applied its outcome itself: outcome is empty and the event only starts nodes",
			"started_by": "kind, at and data of the event that started the chain of a run without a task"}},
		{Kind: EventRunAction, Description: "a running agent asked for an action of its node", Data: map[string]string{
			"node": "node of the run", "action": "name of the action", "launch_stage": "stage the run started in"}},
		{Kind: EventRunLost, Description: "an agent run vanished without an outcome", Data: map[string]string{"node": "node of the run", "run_id": "run id"}},
		{Kind: EventRunActive, Description: "an agent of the task is still running: sent again and again, so that a rule can react before the run ends", Pollable: true, Data: map[string]string{"stage": "stage of the task"}},
		{Kind: EventScheduleTick, Description: "a schedule fired or a reconcile pass looked at the task", Probed: true, Data: map[string]string{"node": "node whose schedule fired", "schedule": "the schedule expression"}},
		{Kind: EventManual, Description: "a person started the node by hand"},
	}
}

// bindEvents snapshots the declared event kinds into cw: the kernel's, then every domain's (in name
// order), with their owners, the kinds a probe pass sends and the kinds that wake a waiting stage.
// A kind declared twice, by two domains or by a domain and the kernel, is an error: the owner of a
// kind decides how a surface hosts it, so a silent override would move kinds between mappers.
func (cw *CompiledWorkflow) bindEvents(def Definition, domains []Domain) error {
	var errs []error
	cw.EventSpecs = map[string]EventSpec{}
	cw.eventOwners = map[string]string{}
	cw.ProbeKinds = []string{EventStageChanged}
	cw.WaitWakeEvents = nil
	declare := func(owner string, s EventSpec) {
		if prev, dup := cw.eventOwners[s.Kind]; dup {
			errs = append(errs, fmt.Errorf("event kind %q is declared by both %q and %q", s.Kind, prev, owner))
			return
		}
		cw.EventSpecs[s.Kind], cw.eventOwners[s.Kind] = s, owner
		if owner == DomainCore {
			return
		}
		if s.Probed && !slices.Contains(cw.ProbeKinds, s.Kind) {
			cw.ProbeKinds = append(cw.ProbeKinds, s.Kind)
		}
		if s.WakesWaiting && !slices.Contains(cw.WaitWakeEvents, s.Kind) {
			cw.WaitWakeEvents = append(cw.WaitWakeEvents, s.Kind)
		}
	}
	for _, s := range coreEvents() {
		declare(DomainCore, s)
	}
	for _, d := range domains {
		for _, s := range d.Events {
			declare(d.Name, s)
		}
		if d.EventsFrom != nil {
			for _, s := range d.EventsFrom(def) {
				declare(d.Name, s)
			}
		}
	}
	cw.ProbeKinds = append(cw.ProbeKinds, EventScheduleTick)
	return errors.Join(errs...)
}

// EventOwner names the domain that declares kind (DomainCore for the kernel's kinds), matching a
// family declared as "prefix.*"; it is empty when no domain declares the kind.
func (cw *CompiledWorkflow) EventOwner(kind string) string {
	if s, ok := cw.EventSpec(kind); ok {
		return cw.eventOwners[s.Kind]
	}
	return ""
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
	s, ok := cw.EventSpec(kind)
	return ok && (s.Pollable || s.Probed || s.WakesWaiting)
}

// checkEvents rejects an `on:` kind that no domain declares and a node filter key that no event lists.
func (c *compiler) checkEvents() error {
	if c.reg == nil {
		return nil
	}
	var errs []error
	for _, k := range slices.Sorted(maps.Keys(c.cw.EventSpecs)) {
		if s := c.cw.EventSpecs[k]; s.Taskless && (s.Pollable || s.Probed || s.WakesWaiting) {
			errs = append(errs, fmt.Errorf("event %q is taskless and pollable: a probe needs a task", k))
		}
	}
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
