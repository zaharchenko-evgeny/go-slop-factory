package air

import (
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

var _ core.PlacementSurface = (*Surface)(nil)

// Place says how Air serves each trigger kind a node or workflow rule listens to: natively through
// an automation trigger, bridged through the reconcile automation's probe pass, or not at all.
func (s *Surface) Place(cw *core.CompiledWorkflow) []core.Placement {
	out := core.TriggerSites(cw)
	for i, p := range out {
		var node core.NodeSpec
		if n, ok := cw.Definition.Workflow.Nodes[p.Node]; ok {
			node = n
		}
		if strings.HasPrefix(p.Node, "rule:") {
			out[i].Verdict, out[i].Detail = s.placeRuleKind(cw, p.Kind)
			continue
		}
		out[i].Verdict, out[i].Detail = s.placeNodeKind(cw, p.Environment, node, p.Kind)
	}
	return out
}

// placeRuleKind places a kind a workflow rule listens to: Air applies rules to the event of a run it
// hosts or of a probe, so only core's own run events and pollable kinds reach them.
func (s *Surface) placeRuleKind(cw *core.CompiledWorkflow, kind string) (core.Verdict, string) {
	switch kind {
	case core.EventRunFinished, core.EventRunLost, core.EventManual:
		return core.VerdictNative, "applied by the run's own report"
	}
	return s.bridgedOrNot(cw, kind)
}

// placeNodeKind places one kind of a node's start rules in one environment.
func (s *Surface) placeNodeKind(cw *core.CompiledWorkflow, env string, node core.NodeSpec, kind string) (core.Verdict, string) {
	keys, _ := triggerkit.OfNode(node) // an invalid key fails Compile
	switch {
	case kind == triggerkit.EventWebhook:
		return core.VerdictNative, "WEBHOOK trigger"
	case kind == core.EventScheduleTick && keys.Schedule != "":
		return core.VerdictNative, "SCHEDULED trigger"
	case kind == core.EventRunFinished && len(node.After) > 0:
		return core.VerdictNative, "chained on the upstream automation"
	case kind == core.EventManual:
		return core.VerdictNative, "started by hand"
	}
	if _, ok := s.mapEvent(cw.Definition, env, node, kind); ok {
		return core.VerdictNative, "EVENT trigger"
	}
	return s.bridgedOrNot(cw, kind)
}

// bridgedOrNot: a kind with no trigger of its own is served by the reconcile pass when it is
// pollable (or schedule.tick, which the pass sends to every active task) and the pass is deployed.
func (s *Surface) bridgedOrNot(cw *core.CompiledWorkflow, kind string) (core.Verdict, string) {
	if len(cw.Definition.Factory.Environments) == 0 {
		return core.VerdictUnsupported, "no reconcile automation is deployed without an environment"
	}
	if kind == core.EventScheduleTick || cw.Pollable(kind) {
		return core.VerdictBridged, "the reconcile automation probes it"
	}
	return core.VerdictUnsupported, "no Air trigger maps it and it is not pollable"
}
