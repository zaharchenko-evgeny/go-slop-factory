package evalkit

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// Plugin registers the evaluators domain, which owns the factory.yaml `evaluators` section.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "evalkit" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{Name: "evaluators", Sections: []string{SectionEvaluators}})
	return nil
}
