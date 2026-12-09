package runtimekit

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// MergeSettings merges settings maps in inheritance order; a nil value clears a key.
func MergeSettings(layers ...map[string]any) map[string]any {
	out := map[string]any{}
	for _, layer := range layers {
		for k, v := range layer {
			if v == nil {
				delete(out, k)
				continue
			}
			out[k] = v
		}
	}
	return out
}

// NodeSettings merges settings in inheritance order:
// defaults -> environment -> role -> agent -> workflow.settings.extra -> node.
func NodeSettings(def core.Definition, envName, nodeName string) map[string]any {
	fc := def.Factory
	env := fc.Environments[envName]
	node := def.Workflow.Nodes[nodeName]
	ag := fc.Agents[node.Agent]
	role := fc.Roles[ag.Role]
	return MergeSettings(
		fc.Defaults.Settings,
		env.Settings,
		role.Settings,
		ag.Settings,
		def.Workflow.Settings.Extra,
		node.Settings,
	)
}
