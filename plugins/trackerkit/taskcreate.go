package trackerkit

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// taskCreateSpec declares task.create. Its target is the environment, not a task, so an event
// without a task can open the one that carries the process state from then on.
func taskCreateSpec() core.EffectSpec {
	return core.EffectSpec{
		Kind:          EffectTaskCreate,
		DefaultTarget: "env",
		Description:   "create a standalone task in the environment's tracker; works for an event without a task",
		Args: map[string]core.ArgSpec{
			"title":  {Type: core.ArgString, Description: "task title"},
			"body":   {Type: core.ArgString, Description: "task body; a map or a list is written as a readable list"},
			"stage":  {Type: core.ArgString, Description: "stage the task starts in"},
			"labels": {Type: core.ArgStringList, Description: "comma-separated labels"},
			"fields": {Type: core.ArgJSON, Description: "custom fields map; the environment's scope fields are added"},
			"key":    {Type: core.ArgString, Description: "stable ID of the source, such as a message ID: the same key never creates a second task"},
		},
		NeedsFrom: trackerNeeds,
		NaturalKey: func(eff core.Effect, _ core.Facts, ev core.Event) string {
			if key := Str(eff.Args["key"]); key != "" {
				return core.EffectKey(eff.Kind, eff.Target.Env, key)
			}
			return core.EffectKey(eff.Kind, eff.Target.Env, ev.Key, Str(eff.Args["title"]))
		},
	}
}

// taskCreator applies task.create through the environment's tracker.
type taskCreator struct{ cw *core.CompiledWorkflow }

func newTaskCreateExtension(cw *core.CompiledWorkflow, _ *core.Registry) (core.Extension, error) {
	return core.Extension{Effects: taskCreator{cw: cw}}, nil
}

func (taskCreator) Name() string    { return EffectTaskCreate }
func (taskCreator) Kinds() []string { return []string{EffectTaskCreate} }

func (c taskCreator) Apply(ctx context.Context, eff core.Effect) error {
	disp := core.EffectDispatcherFrom(ctx)
	if disp == nil {
		return errors.New("task.create needs an engine")
	}
	env, ok := c.cw.Definition.Factory.Environments[eff.Target.Env]
	if !ok {
		return fmt.Errorf("task.create: unknown environment %q", eff.Target.Env)
	}
	stage := Str(eff.Args["stage"])
	if err := checkStage(c.cw, stage); err != nil {
		return err
	}
	name := EnvTracker(c.cw.Definition, eff.Target.Env)
	tr, ok := disp.Tracker(name)
	if !ok {
		return fmt.Errorf("task.create: environment %q has no tracker %q", eff.Target.Env, name)
	}
	creator, ok := tr.(core.TaskCreator)
	if !ok {
		return fmt.Errorf("task.create: tracker %q cannot create standalone tasks", name)
	}
	body, err := taskBody(eff.Args["body"])
	if err != nil {
		return err
	}
	fields, err := fieldsArg(eff.Args["fields"])
	if err != nil {
		return err
	}
	_, err = creator.CreateTask(ctx, core.NewTaskSpec{
		Title: strings.TrimSpace(Str(eff.Args["title"])), Body: body, Stage: stage,
		Labels: StrList(eff.Args["labels"]), Fields: ScopedFields(fields, env.Scope), Key: eff.Key,
	})
	return err
}

// ScopedFields returns fields plus every scope field they do not set, so a new task falls into its environment.
func ScopedFields(fields, scope map[string]string) map[string]string {
	if len(scope) == 0 {
		return fields
	}
	out := core.CloneMap(scope)
	for k, v := range fields {
		out[k] = v
	}
	return out
}

// taskBody renders the body argument. Event data is untrusted, so it must not carry a factory marker.
func taskBody(v any) (string, error) {
	var body string
	switch t := v.(type) {
	case nil:
	case string:
		body = t
	default:
		var err error
		if body, err = FormatValue("", t); err != nil {
			return "", fmt.Errorf("task.create: body: %w", err)
		}
	}
	return NoMarkers(body), nil
}

func fieldsArg(v any) (map[string]string, error) {
	switch m := v.(type) {
	case nil:
		return nil, nil
	case map[string]string:
		return m, nil
	case map[string]any:
		out := make(map[string]string, len(m))
		for k, x := range m {
			out[k] = Str(x)
		}
		return out, nil
	}
	return nil, fmt.Errorf("task.create: fields must be a map, got %T", v)
}

func checkStage(cw *core.CompiledWorkflow, stage string) error {
	if stage == "" {
		return errors.New("task.create needs a stage")
	}
	if _, ok := cw.Stages[stage]; !ok {
		return fmt.Errorf("task.create: unknown stage %q", stage)
	}
	return nil
}

// validateTaskCreate refuses a task.create or issue.create whose title or stage is missing or wrong before an event meets it.
func validateTaskCreate(cw *core.CompiledWorkflow) []error {
	var errs []error
	for _, rule := range cw.Rules {
		for _, eff := range rule.Do {
			if stage := Str(eff.Args["stage"]); eff.Kind == EffectIssueCreate && stage != "" {
				if _, ok := cw.Stages[stage]; !ok {
					errs = append(errs, fmt.Errorf("rule %q: issue.create: unknown stage %q", rule.ID, stage))
				}
			}
			if eff.Kind != EffectTaskCreate {
				continue
			}
			if Str(eff.Args["title"]) == "" {
				errs = append(errs, fmt.Errorf("rule %q: task.create needs a title", rule.ID))
			}
			if stage := Str(eff.Args["stage"]); !strings.HasPrefix(stage, "$") {
				if err := checkStage(cw, stage); err != nil {
					errs = append(errs, fmt.Errorf("rule %q: %w", rule.ID, err))
				}
			}
		}
	}
	return errs
}
