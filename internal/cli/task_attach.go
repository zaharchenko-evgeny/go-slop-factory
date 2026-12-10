package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"sort"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func (a *App) cmdTaskAttach(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task attach", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	stage := fs.String("stage", "", "stage to set on the attached task")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task attach <ref> [--stage S] [--env E] [--tracker TR]")}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	if err := validateWorkflowStage(f.Workflow, *stage); err != nil {
		return err
	}
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	envResolved, ref, err := bindTask(ctx, f.Engine, *envName, ref)
	if err != nil {
		return err
	}
	tr, _ := f.Engine.Tracker(ref.Tracker)
	facts, err := tr.ReadTask(ctx, ref)
	if err != nil {
		return err
	}
	surf, _, err := a.resolveSurface(f.Def, surfaceOverride)
	if err != nil {
		return err
	}
	nonce := fmt.Sprint(time.Now().UTC().UnixNano())
	if err := applyAttachScope(ctx, surf, f.Def, envResolved, ref, facts.Fields, nonce); err != nil {
		return err
	}
	wantStage := *stage
	if wantStage == "" && facts.Stage == "" {
		wantStage = defaultEntryStage(f.Def.Workflow)
	}
	if wantStage != "" && facts.Stage != wantStage {
		ev := core.Event{
			Key:         core.EffectKey("attach.stage", ref.Tracker, ref.ID, wantStage, nonce),
			Kind:        trackerkit.EventStageSetRequested,
			Environment: envResolved,
			Task:        ref,
			At:          time.Now().UTC(),
			Data:        map[string]any{"value": wantStage},
		}
		if _, err := surf.Submit(ctx, f.Def, core.Delivery{Event: ev}); err != nil {
			return fmt.Errorf("set stage %q: %w", wantStage, err)
		}
	}
	facts, err = tr.ReadTask(ctx, ref)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, facts)
	}
	fmt.Fprintf(a.Stdout, "attached %s:%s stage=%s %s\n", facts.Tracker, facts.ID, facts.Stage, facts.Title)
	return nil
}

// applyAttachScope sets each scope field of the environment that the task does not carry yet.
func applyAttachScope(ctx context.Context, surf core.Surface, def core.Definition, envResolved string, ref core.TaskRef, fields map[string]string, nonce string) error {
	envSpec := def.Factory.Environments[envResolved]
	scopeKeys := make([]string, 0, len(envSpec.Scope))
	for k := range envSpec.Scope {
		scopeKeys = append(scopeKeys, k)
	}
	sort.Strings(scopeKeys)
	for _, k := range scopeKeys {
		v := envSpec.Scope[k]
		if fields[k] != v {
			ev := core.Event{
				Key:         core.EffectKey("attach.field", ref.Tracker, ref.ID, k, v, nonce),
				Kind:        trackerkit.EventFieldSetRequested,
				Environment: envResolved,
				Task:        ref,
				At:          time.Now().UTC(),
				Data:        map[string]any{"field": k, "value": v},
			}
			if _, err := surf.Submit(ctx, def, core.Delivery{Event: ev}); err != nil {
				return fmt.Errorf("apply scope %s=%s: %w", k, v, err)
			}
		}
	}
	return nil
}
