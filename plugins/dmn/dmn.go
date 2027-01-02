// Package dmn lets a factory keep its business rules in DMN decision tables. The effect decision.make
// evaluates one on the values of a task and stores the result there, so a later condition can read it.
package dmn

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const (
	name = "dmn"
	// section keeps the text of the .dmn files by name. The format fills it, nobody writes it by hand.
	section = "decisions"
)

// Plugin registers the .dmn format and the effect decision.make.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return name }

func (plugin) Register(r *core.Registry) error {
	r.RegisterWorkflowFormat(Format{})
	r.RegisterDomain(core.Domain{
		Name: name, Sections: []string{section}, Validate: validate,
		Effects: []core.EffectSpec{{
			Kind: processkit.EffectDecisionMake, DefaultTarget: "task", Description: "evaluate a DMN decision and store the result as state.<key>",
			Args: map[string]core.ArgSpec{
				"decision": {Type: core.ArgString, Description: "ID of the decision"},
				"input":    {Type: core.ArgJSON, Description: "more values by name, next to the process values of the task"},
				"key":      {Type: core.ArgString, Description: "process value that gets the result"},
			},
			NaturalKey: func(eff core.Effect, _ core.Facts, ev core.Event) string {
				return core.EffectKey(eff.Kind, eff.Target.Tracker, eff.Target.ID, text(eff, "key"), ev.Key)
			},
		}},
		Extension: func(cw *core.CompiledWorkflow, _ *core.Registry) (core.Extension, error) {
			d, err := of(cw.Definition.Factory)
			if err != nil || len(d) == 0 {
				return core.Extension{}, err
			}
			return core.Extension{Effects: handler{d}}, nil
		},
	})
	return nil
}

// Format reads .dmn files.
type Format struct{}

func (Format) Name() string   { return name }
func (Format) Suffix() string { return ".dmn" }

// Load checks the files and keeps their text in the definition.
func (Format) Load(def *core.Definition, files []string) error {
	all, texts := decisions{}, map[string]any{}
	for _, f := range files {
		raw, err := core.ReadDefinitionFile(*def, f)
		if err != nil {
			return err
		}
		if err := all.add(raw); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		texts[f] = string(raw)
	}
	if err := all.check(); err != nil {
		return err
	}
	def.Factory.Config = maps.Clone(def.Factory.Config)
	if def.Factory.Config == nil {
		def.Factory.Config = map[string]any{}
	}
	def.Factory.Config[section] = texts
	return nil
}

// of reads the decisions that Load kept.
func of(fc core.FactoryConfig) (decisions, error) {
	var texts map[string]string
	if _, err := fc.Section(section, &texts); err != nil {
		return nil, err
	}
	out := decisions{}
	for _, f := range slices.Sorted(maps.Keys(texts)) {
		if err := out.add([]byte(texts[f])); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
	}
	return out, out.check()
}

func text(eff core.Effect, arg string) string { return trackerkit.Str(eff.Args[arg]) }

func validate(cw *core.CompiledWorkflow, _ *core.Registry, _ string) []error {
	all, err := of(cw.Definition.Factory)
	if err != nil {
		return []error{err}
	}
	var errs []error
	for _, r := range cw.Rules {
		for _, eff := range r.Do {
			if eff.Kind != processkit.EffectDecisionMake {
				continue
			}
			id, key := trackerkit.Str(eff.Args["decision"]), trackerkit.Str(eff.Args["key"])
			if all[id] == nil && !strings.HasPrefix(id, "$") {
				errs = append(errs, fmt.Errorf("rule %q: no .dmn file under `workflow` has the decision %q", r.ID, id))
			}
			if key == "" || processkit.StateKey(key) != key {
				errs = append(errs, fmt.Errorf("rule %q: %s needs a key of letters, digits and _, not %q", r.ID, eff.Kind, key))
			}
		}
	}
	return errs
}

type handler struct{ all decisions }

func (handler) Name() string    { return name }
func (handler) Kinds() []string { return []string{processkit.EffectDecisionMake} }

func (h handler) Apply(ctx context.Context, eff core.Effect) error {
	disp := core.EffectDispatcherFrom(ctx)
	if disp == nil {
		return errors.New("decision.make needs an engine")
	}
	input, _ := eff.Args["input"].(map[string]any)
	// An effect before this one may have changed the process values, which the arguments do not show.
	tr, ok := disp.Tracker(eff.Target.Tracker)
	if !ok {
		return fmt.Errorf("unknown tracker %q", eff.Target.Tracker)
	}
	task, err := tr.ReadTask(ctx, core.TaskRef{Tracker: eff.Target.Tracker, ID: eff.Target.ID})
	if err != nil {
		return err
	}
	state, err := trackerkit.StateValues(task)
	if err != nil {
		return err
	}
	result, err := h.all.evaluate(text(eff, "decision"), func(name string) any {
		if v, ok := input[name]; ok {
			return normal(v)
		}
		return normal(state[name])
	})
	if err != nil {
		return err
	}
	return disp.DispatchEffect(ctx, core.Effect{Key: eff.Key + "|state", Kind: processkit.EffectStateSet, Target: eff.Target,
		Args: map[string]any{"key": text(eff, "key"), "value": result}})
}
