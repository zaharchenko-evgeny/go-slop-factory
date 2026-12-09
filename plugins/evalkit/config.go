package evalkit

import (
	"fmt"
	"maps"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// EvalConfig configures an optional evaluation plugin.
// Enabled defaults to false so evaluators remain opt-in.
type EvalConfig struct {
	Adapter string         `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	Enabled bool           `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Suite   string         `yaml:"suite,omitempty" json:"suite,omitempty"`
	Config  map[string]any `yaml:"-" json:"config,omitempty"`
}

const Slot = "eval.adapter"

type Factory func(name string, cfg EvalConfig) (Evaluator, error)

// SectionEvaluators is the factory.yaml key this kit owns.
const SectionEvaluators = "evaluators"

// Evaluators decodes the `evaluators` section of def. EvalConfig.Config holds every key of an
// entry except `adapter`.
func Evaluators(def core.Definition) (map[string]EvalConfig, error) {
	var typed map[string]EvalConfig
	var rest map[string]map[string]any
	if ok, err := def.Factory.Section(SectionEvaluators, &typed); !ok || err != nil {
		return nil, err
	}
	if _, err := def.Factory.Section(SectionEvaluators, &rest); err != nil {
		return nil, err
	}
	for name, cfg := range typed {
		extra := maps.Clone(rest[name])
		delete(extra, "adapter")
		if len(extra) > 0 {
			cfg.Config = extra
		}
		typed[name] = cfg
	}
	return typed, nil
}

func Open(reg *core.Registry, name string, cfg EvalConfig) (Evaluator, error) {
	adapter := cfg.Adapter
	if adapter == "" {
		adapter = name
	}
	fn, ok := core.LookupSlot[Factory](reg, Slot, adapter)
	if !ok {
		return nil, fmt.Errorf("unknown evaluator adapter %q (registered: %v)", adapter, core.ListSlot(reg, Slot))
	}
	return fn(name, cfg)
}
