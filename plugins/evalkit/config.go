package evalkit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"gopkg.in/yaml.v3"
)

// EvalConfig configures an optional evaluation plugin.
// Enabled defaults to false so evaluators remain opt-in.
type EvalConfig struct {
	Adapter string         `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	Enabled bool           `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Suite   string         `yaml:"suite,omitempty" json:"suite,omitempty"`
	Config  map[string]any `yaml:",inline" json:"config,omitempty"`
}

const Slot = "eval.adapter"

type Factory func(name string, cfg EvalConfig) (Evaluator, error)

func LoadConfig(ctx context.Context, dir string) (map[string]EvalConfig, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "factory.yaml"))
	if err != nil {
		return nil, fmt.Errorf("read evaluator configuration: %w", err)
	}
	var config struct {
		Evaluators map[string]EvalConfig `yaml:"evaluators"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("parse evaluator configuration: %w", err)
	}
	return config.Evaluators, nil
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
