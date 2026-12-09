package core

import (
	"maps"
)

// NodeProbeEvents builds the synthetic wake events that cover every start rule of nodeName, from the
// kinds and data of its triggers. Used by `factory begin` to check eligibility.
func NodeProbeEvents(cw *CompiledWorkflow, envName string, ref TaskRef, stage, nodeName string) []Event {
	if _, ok := cw.Definition.Workflow.Nodes[nodeName]; !ok {
		return nil
	}
	var out []Event
	for _, t := range cw.TriggersOf(nodeName) {
		if t.Manual {
			continue
		}
		for _, kind := range t.SortedKinds() {
			key := t.Suffix
			if key == "" || len(t.SortedKinds()) > 1 {
				key = kind
			}
			out = append(out, probeEvent(envName, ref, stage, nodeName, kind, key, t.Data))
		}
	}
	if len(out) == 0 {
		out = append(out, probeEvent(envName, ref, stage, nodeName, EventStageChanged, "default", nil))
	}
	return out
}

func probeEvent(envName string, ref TaskRef, stage, nodeName, kind, suffix string, probe map[string]any) Event {
	data := maps.Clone(probe)
	if data == nil {
		data = map[string]any{}
	}
	if stage != "" {
		data["stage"] = stage
	}
	return Event{
		Key:         EffectKey("probe", kind, envName, ref.String(), nodeName, suffix),
		Kind:        kind,
		Environment: envName,
		Task:        ref,
		Data:        data,
	}
}
