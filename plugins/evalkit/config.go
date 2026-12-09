package evalkit

import (
	"fmt"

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

// ParseConfig decodes a core.EvaluatorConfig into a typed evalkit.EvalConfig.
func ParseConfig(ec core.EvaluatorConfig) (EvalConfig, error) {
	cfg := EvalConfig{Adapter: ec.Adapter, Config: ec.Config}
	if err := ec.Decode(&cfg); err != nil {
		return EvalConfig{}, err
	}
	cfg.Adapter = ec.Adapter
	return cfg, nil
}

// ParseConfigs decodes every entry from FactoryConfig.Evaluators into typed evalkit.EvalConfig values.
func ParseConfigs(raw map[string]core.EvaluatorConfig) (map[string]EvalConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]EvalConfig, len(raw))
	for name, ec := range raw {
		cfg, err := ParseConfig(ec)
		if err != nil {
			return nil, fmt.Errorf("evaluator %q: %w", name, err)
		}
		out[name] = cfg
	}
	return out, nil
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
