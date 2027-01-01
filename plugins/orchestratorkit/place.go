package orchestratorkit

import (
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

var _ core.PlacementSurface = (*Runtime)(nil)

// Place reports how a hosting surface serves each trigger site in cw: natively when its
// runtime, probes, waiting-stage wakes, configured EventSources/trackers, or workflow-derived
// effects produce the kind, and unsupported otherwise.
func (s *Runtime) Place(cw *core.CompiledWorkflow) []core.Placement {
	out := core.TriggerSites(cw)
	derived := derivedKinds(cw)
	produced := map[string]map[string]bool{}
	for i, p := range out {
		env := p.Environment
		if produced[env] == nil {
			produced[env] = core.ProducedEvents(s.reg, cw.Definition, env, s.cfg.Extra)
		}
		v, detail, fix := placeKind(cw, p.Kind, produced[env], derived[env])
		out[i].Verdict, out[i].Detail, out[i].Fix = v, detail, fix
	}
	return out
}

func placeKind(cw *core.CompiledWorkflow, kind string, produced, derived map[string]bool) (core.Verdict, string, string) {
	switch kind {
	case core.EventStageChanged:
		return core.VerdictNative, "probed on reconcile and emitted by tracker polling", ""
	case core.EventRunFinished:
		return core.VerdictNative, "emitted when an agent run finishes", ""
	case core.EventRunAction:
		return core.VerdictNative, "emitted when a running agent calls an action", ""
	case core.EventRunLost:
		return core.VerdictNative, "emitted when a run is lost on recovery", ""
	case core.EventRunActive:
		return core.VerdictNative, "sent on every poll while an agent of the task runs", ""
	case core.EventScheduleTick:
		return core.VerdictNative, "probed on reconcile and fired by cron", ""
	case core.EventManual:
		return core.VerdictNative, "submitted by hand via factory trigger", ""
	}
	if spec, ok := cw.EventSpec(kind); ok {
		if spec.Probed {
			return core.VerdictNative, "probed on reconcile", ""
		}
		if spec.WakesWaiting {
			return core.VerdictNative, "emitted when a waiting stage wakes", ""
		}
	}
	if matchesProduced(produced, kind) {
		return core.VerdictNative, "emitted by a configured event source or tracker", ""
	}
	if derived[kind] {
		return core.VerdictNative, "derived from a workflow effect", ""
	}
	return core.VerdictUnsupported,
		"no configured event source, tracker, probe, or effect produces this kind on this surface",
		"configure an event source or tracker that emits this kind, or drop it from on:"
}

func matchesProduced(produced map[string]bool, kind string) bool {
	if produced[kind] {
		return true
	}
	for k := range produced {
		if pfx, ok := strings.CutSuffix(k, "*"); ok && strings.HasPrefix(kind, pfx) {
			return true
		}
	}
	return false
}

func derivedKinds(cw *core.CompiledWorkflow) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	envs := make([]string, 0, len(cw.Definition.Factory.Environments))
	for env := range cw.Definition.Factory.Environments {
		envs = append(envs, env)
	}
	if len(envs) == 0 {
		envs = []string{""}
	}
	for _, env := range envs {
		set := map[string]bool{}
		for _, r := range cw.Rules {
			if len(r.Environments) > 0 && !r.Environments[env] {
				continue
			}
			for _, ef := range r.Do {
				spec, ok := cw.EffectSpecs[ef.Kind]
				if !ok || spec.Derived == nil {
					continue
				}
				for _, d := range spec.Derived(core.Effect{Kind: ef.Kind}) {
					if d.Kind != "" {
						set[d.Kind] = true
					}
				}
			}
		}
		out[env] = set
	}
	return out
}
