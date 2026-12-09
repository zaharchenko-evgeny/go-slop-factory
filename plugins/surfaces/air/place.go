package air

import (
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

var _ core.PlacementSurface = (*Surface)(nil)

// served is how Air serves one kind of one trigger: the verdict, and the Air triggers a native one
// deploys. Place and the deploy plan both read it, so what validate reports is what deploy builds.
type served struct {
	verdict  core.Verdict
	detail   string
	triggers []Trigger
}

func native(detail string, trigs ...Trigger) served {
	return served{verdict: core.VerdictNative, detail: detail, triggers: trigs}
}

// Place says how Air serves each trigger kind a node or workflow rule listens to: natively through
// an automation trigger, bridged through the reconcile automation's probe pass, or not at all.
func (s *Surface) Place(cw *core.CompiledWorkflow) []core.Placement {
	out := core.TriggerSites(cw)
	for i, p := range out {
		r := s.placeSite(cw, p.Environment, p.Node, p.Kind)
		out[i].Verdict, out[i].Detail = r.verdict, r.detail
	}
	return out
}

// placeSite places one kind of one owner (a node or "rule:<id>") in one environment: the best way
// any of the owner's triggers that list the kind is served.
func (s *Surface) placeSite(cw *core.CompiledWorkflow, env, owner, kind string) served {
	best := served{verdict: core.VerdictUnsupported, detail: "no trigger lists it"}
	rank := map[core.Verdict]int{core.VerdictUnsupported: 0, core.VerdictBridged: 1, core.VerdictNative: 2}
	found := false
	for _, t := range cw.TriggersOf(owner) {
		if !slices.Contains(t.Kinds, kind) {
			continue
		}
		if r, err := s.serve(cw, env, t, kind); err == nil && (!found || rank[r.verdict] > rank[best.verdict]) {
			best, found = r, true
		}
	}
	return best
}

// serve decides how Air serves kind for trigger t in env. Native means the result carries the
// automation triggers deploy builds, except for the kinds Air applies without a trigger of their own.
func (s *Surface) serve(cw *core.CompiledWorkflow, env string, t core.CompiledTrigger, kind string) (served, error) {
	if t.IsRule() {
		// Air applies rules to the event of a run it hosts or of a probe, so only core's own run events and pollable kinds reach them.
		switch kind {
		case core.EventRunFinished, core.EventRunLost, core.EventManual:
			return native("applied by the run's own report"), nil
		}
		return s.bridgedOrNot(cw, kind), nil
	}
	switch {
	case kind == triggerkit.EventWebhook:
		return native("WEBHOOK trigger", Trigger{TriggerType: "WEBHOOK"}), nil
	case kind == core.EventScheduleTick && t.Taskless && t.Data["schedule"] != nil:
		schedule, _ := t.Data["schedule"].(string)
		tz, _ := t.Data["timezone"].(string)
		trig, err := scheduled(schedule, tz)
		return native("SCHEDULED trigger", trig), err
	case kind == core.EventRunFinished && len(t.Upstream) > 0:
		return native("chained on the upstream automation"), nil
	}
	if trigs, ok := s.mapEvent(cw, env, t, kind); ok {
		return native("EVENT trigger", trigs...), nil
	}
	if kind == core.EventManual {
		return native("started by hand"), nil
	}
	return s.bridgedOrNot(cw, kind), nil
}

// bridgedOrNot: a kind with no trigger of its own is served by the reconcile pass when a probe can
// find it (the kind is pollable and not taskless) and the pass is deployed.
func (s *Surface) bridgedOrNot(cw *core.CompiledWorkflow, kind string) served {
	switch spec, _ := cw.EventSpec(kind); {
	case len(cw.Definition.Factory.Environments) == 0:
		return served{verdict: core.VerdictUnsupported, detail: "no reconcile automation is deployed without an environment"}
	case spec.Taskless:
		return served{verdict: core.VerdictUnsupported, detail: "it carries no task, so a probe cannot find it and no Air trigger maps it"}
	case cw.Pollable(kind):
		return served{verdict: core.VerdictBridged, detail: "the reconcile automation probes it"}
	}
	return served{verdict: core.VerdictUnsupported, detail: "no Air trigger maps it and it is not pollable"}
}
