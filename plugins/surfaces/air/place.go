package air

import (
	"fmt"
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
	fix      string // advice for an unsupported verdict; empty means core's generic advice
	triggers []Trigger
}

func native(detail string, trigs ...Trigger) served {
	return served{verdict: core.VerdictNative, detail: detail, triggers: trigs}
}

// Place says how Air serves each trigger kind a node or workflow rule listens to: natively through
// an automation trigger, or not at all. A rule kind may also be bridged through the reconcile
// automation's probe pass, because the rule's effects apply inside that pass; a node start never is,
// because the reconcile session only acknowledges run.start, so only an Air trigger starts a node.
func (s *Surface) Place(cw *core.CompiledWorkflow) []core.Placement {
	out := core.TriggerSites(cw)
	for i, p := range out {
		r := s.placeSite(cw, p.Environment, p.Node, p.Kind)
		out[i].Verdict, out[i].Detail, out[i].Fix = r.verdict, r.detail, r.fix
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
		case core.EventRunFinished, core.EventRunAction, core.EventRunLost, core.EventManual:
			return native("applied by the run's own report"), nil
		case triggerkit.EventWebhook:
			if hooks, err := ruleWebhooks(cw); err != nil || len(hooks) > 0 && len(cw.Definition.Factory.Environments) > 0 {
				return native("WEBHOOK trigger of an automation that runs factory trigger"), err
			}
		}
		return s.bridgedOrNot(cw, kind), nil
	}
	switch {
	case kind == triggerkit.EventWebhook:
		return native("WEBHOOK trigger", Trigger{TriggerType: "WEBHOOK"}), nil
	case kind == core.EventScheduleTick && ownSchedule(t):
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
	switch kind {
	case core.EventManual:
		return native("started by hand"), nil
	case core.EventScheduleTick:
		return s.heartbeat()
	}
	return s.noNodeStart(cw, kind), nil
}

// ownSchedule reports whether t is a node's own schedule: trigger, which carries the cron.
func ownSchedule(t core.CompiledTrigger) bool { return t.Taskless && t.Data["schedule"] != nil }

// hasHeartbeat reports whether the node starts from the configured heartbeat cron.
func (s *Surface) hasHeartbeat(cw *core.CompiledWorkflow, nodeName string) bool {
	if s.cfg.Heartbeat == "" {
		return false
	}
	for _, t := range cw.TriggersOf(nodeName) {
		if slices.Contains(t.Kinds, core.EventScheduleTick) && !ownSchedule(t) {
			return true
		}
	}
	return false
}

// checkHeartbeat rejects a heartbeat that is not a schedule.
func (s *Surface) checkHeartbeat() error {
	if s.cfg.Heartbeat == "" {
		return nil
	}
	if _, err := triggerkit.ParseSchedule(s.cfg.Heartbeat, "UTC"); err != nil {
		return fmt.Errorf("surfaces.%s.heartbeat: %w", s.name, err)
	}
	return nil
}

// heartbeat serves a node's schedule.tick that has no schedule: of its own with one SCHEDULED
// trigger of the configured cron.
func (s *Surface) heartbeat() (served, error) {
	if s.cfg.Heartbeat == "" {
		return served{verdict: core.VerdictUnsupported, detail: "no schedule: of its own and no heartbeat configured, so no Air trigger fires it",
			fix: fmt.Sprintf("set surfaces.%s.heartbeat to a cron (one Air session per node per tick) or drop schedule.tick from on:", s.name)}, nil
	}
	trig, err := scheduled(s.cfg.Heartbeat, "UTC")
	if err != nil {
		return served{}, fmt.Errorf("surfaces.%s.heartbeat: %w", s.name, err)
	}
	return native("SCHEDULED heartbeat trigger", trig), nil
}

// noNodeStart is the verdict for a node's kind that no Air trigger serves. The reconcile pass cannot
// stand in: inside an Air session run.start is only acknowledged, and Air offers no listing of
// active runs to start nodes from there without duplicates.
func (s *Surface) noNodeStart(cw *core.CompiledWorkflow, kind string) served {
	if spec, _ := cw.EventSpec(kind); spec.Taskless {
		return served{verdict: core.VerdictUnsupported, detail: "it carries no task, so a probe cannot find it and no Air trigger maps it"}
	}
	return served{verdict: core.VerdictUnsupported,
		detail: "no Air trigger maps it, and the reconcile pass cannot start a node on Air: run.start is only acknowledged there",
		fix:    fmt.Sprintf("add a native trigger mapper for the kind to the tracker or VCS plugin, or list schedule.tick in on: and set surfaces.%s.heartbeat", s.name)}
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
