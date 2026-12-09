package logs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// newExtension builds the handler of every declared sink that is registered and fans log.put out to them.
// A sink name without a registered handler is skipped.
func newExtension(cw *core.CompiledWorkflow, reg *core.Registry) (core.Extension, error) {
	sinks, err := Sinks(cw.Definition.Factory)
	if err != nil {
		return core.Extension{}, err
	}
	var out fanout
	for _, s := range sinks {
		if !reg.HasEffectHandler(s.Name) {
			continue
		}
		h, err := reg.NewEffectHandler(s.Name, s.Config)
		if err != nil {
			_ = out.Close()
			return core.Extension{}, fmt.Errorf("init effect handler %q: %w", s.Name, err)
		}
		out.sinks = append(out.sinks, h)
	}
	if len(out.sinks) == 0 {
		return core.Extension{}, nil
	}
	return core.Extension{Effects: &out}, nil
}

func validateSinks(cw *core.CompiledWorkflow, _ *core.Registry, _ string) []error {
	if _, err := Sinks(cw.Definition.Factory); err != nil {
		return []error{err}
	}
	return nil
}

// fanout is one EffectHandler that applies an effect to every sink that handles its kind, in order.
type fanout struct{ sinks []core.EffectHandler }

func (f *fanout) Name() string { return "logs" }

func (f *fanout) Kinds() []string {
	var kinds []string
	for _, h := range f.sinks {
		for _, k := range h.Kinds() {
			if !slices.Contains(kinds, k) {
				kinds = append(kinds, k)
			}
		}
	}
	return kinds
}

func (f *fanout) Apply(ctx context.Context, eff core.Effect) error {
	for _, h := range f.sinks {
		if !slices.Contains(h.Kinds(), eff.Kind) {
			continue
		}
		if err := h.Apply(ctx, eff); err != nil {
			return fmt.Errorf("sink %s: %w", h.Name(), err)
		}
	}
	return nil
}

// Close closes every sink that holds a resource.
func (f *fanout) Close() error {
	var errs []error
	for _, h := range f.sinks {
		if c, ok := h.(io.Closer); ok {
			errs = append(errs, c.Close())
		}
	}
	return errors.Join(errs...)
}
