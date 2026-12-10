package runtimekit

import (
	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// PromptData is the data a role prompt renders from and `factory begin` reports. It holds the core facts
// (task, env, run), the node and its settings, and every fact namespace of cw. Extras come from the kits
// and the surface: an extra replaces the key it names, and a nil extra removes that key and keeps the
// namespace of the same name out of the data.
func PromptData(def core.Definition, cw *core.CompiledWorkflow, envName, nodeName string, facts core.Facts, extra map[string]any) map[string]any {
	data := map[string]any{
		"task":     taskPromptData(facts.Task),
		"env":      envName,
		"node":     nodeName,
		"settings": NodeSettings(def, envName, nodeName),
	}
	if facts.Run != nil {
		data["run"] = facts.Run
	}
	for _, ns := range cw.FactNamespaces {
		if _, claimed := extra[ns]; !claimed {
			data[ns] = facts.Namespaces[ns]
		}
	}
	for k, v := range extra {
		if v == nil {
			delete(data, k)
		} else {
			data[k] = v
		}
	}
	return data
}

func taskPromptData(tf core.TaskFacts) map[string]any {
	return map[string]any{
		"id":       tf.ID,
		"title":    tf.Title,
		"body":     trackerkit.Body(tf),
		"stage":    tf.Stage,
		"url":      tf.URL,
		"labels":   trackerkit.Labels(tf),
		"fields":   tf.Fields,
		"comments": trackerkit.Comments(tf),
	}
}
