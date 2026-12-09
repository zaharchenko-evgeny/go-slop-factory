package core

import (
	"maps"
	"slices"
	"strings"
)

// NodeProbeEvents builds the synthetic wake events that cover every start rule of nodeName, from the
// event kinds and Probe data of the compiled rules. Used by `factory begin` to check eligibility.
func NodeProbeEvents(cw *CompiledWorkflow, envName string, ref TaskRef, stage, nodeName string) []Event {
	if _, ok := cw.Definition.Workflow.Nodes[nodeName]; !ok {
		return nil
	}
	prefix := "node:" + nodeName + ":start"
	var out []Event
	for _, r := range cw.Rules {
		suffix, ok := strings.CutPrefix(r.ID, prefix)
		if !ok || (suffix != "" && suffix[0] != ':') {
			continue
		}
		suffix = strings.TrimPrefix(suffix, ":")
		for _, kind := range slices.Sorted(maps.Keys(r.On)) {
			key := suffix
			if key == "" || len(r.On) > 1 {
				key = kind
			}
			out = append(out, probeEvent(envName, ref, stage, nodeName, kind, key, r.Probe))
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
