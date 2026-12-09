package observerkit

import (
	"context"
	"fmt"
	"maps"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Plugin registers the observers domain, which owns the factory.yaml `observers` section.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "observerkit" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{Name: "observers", Sections: []string{Section}, Validate: validate})
	return nil
}

// validate reports a malformed section and observers whose adapter is not registered.
func validate(cw *core.CompiledWorkflow, reg *core.Registry, _ string) []error {
	specs, err := Observers(cw.Definition.Factory)
	if err != nil {
		return []error{err}
	}
	var errs []error
	for _, obs := range specs {
		adapter := obs.EffectiveAdapter()
		if !reg.HasObserver(adapter) {
			errs = append(errs, fmt.Errorf("observer %q: unknown adapter %q", obs.Name, adapter))
		}
	}
	return errs
}

// Open constructs and composes every enabled observer declared in def. Callers hand the result to
// core.EngineOptions.Observer and must call core.CloseObserver when done to flush buffered telemetry.
func Open(ctx context.Context, def core.Definition, reg *core.Registry) (core.Observer, error) {
	observers, err := OpenAll(ctx, def, reg)
	if err != nil {
		return nil, err
	}
	return core.NewMultiObserver(observers...), nil
}

// OpenAll constructs every enabled observer declared in def, without composing them.
func OpenAll(ctx context.Context, def core.Definition, reg *core.Registry) ([]core.Observer, error) {
	if reg == nil {
		return nil, nil
	}
	specs, err := Observers(def.Factory)
	if err != nil {
		return nil, err
	}
	var observers []core.Observer
	for _, spec := range specs {
		if !spec.IsEnabled() {
			continue
		}
		cfg := make(map[string]any, len(spec.Config)+1)
		maps.Copy(cfg, spec.Config)
		if _, has := cfg["factory"]; !has && def.Factory.Name != "" {
			cfg["factory"] = def.Factory.Name
		}
		obs, err := reg.NewObserver(spec.Name, spec.EffectiveAdapter(), cfg)
		if err != nil {
			_ = core.CloseObserver(ctx, core.NewMultiObserver(observers...))
			return nil, fmt.Errorf("init observer %q (%s): %w", spec.Name, spec.EffectiveAdapter(), err)
		}
		observers = append(observers, obs)
	}
	return observers, nil
}
