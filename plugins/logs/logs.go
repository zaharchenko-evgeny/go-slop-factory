// Package logs is the run-log domain kit: it owns the factory.yaml `logs` section and the log.put effect kind
// that log sink plugins handle, and fans log.put out to the sinks the section names.
package logs

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// EffectLogPut is the run-log effect kind handled by log sinks (jsonl, air, exec).
const EffectLogPut = "log.put"

// Plugin registers the "logs" domain with the log.put effect spec. Sinks register only handlers,
// so several sinks can coexist without claiming the same effect kind.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "logs" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name:     "logs",
		Sections: []string{Section},
		Effects: []core.EffectSpec{{
			Kind:          EffectLogPut,
			DefaultTarget: "task",
			Description:   "write a structured run log entry to configured sinks",
			Args: map[string]core.ArgSpec{
				"summary": {Type: core.ArgString, Description: "log summary text"},
				"run_id":  {Type: core.ArgString, Description: "run identifier"},
				"data":    {Type: core.ArgJSON, Description: "structured log payload"},
			},
			Optional:        true,
			AllowWhenHalted: true,
		}},
		Validate:  validateSinks,
		Extension: newExtension,
	})
	return nil
}
