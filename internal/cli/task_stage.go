package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// StageResult is the JSON payload of `factory task stage`.
type StageResult struct {
	Tracker       string           `json:"tracker"`
	ID            string           `json:"id"`
	Title         string           `json:"title,omitempty"`
	PreviousStage string           `json:"previous_stage,omitempty"`
	Stage         string           `json:"stage"`
	URL           string           `json:"url,omitempty"`
	Tick          *core.TickResult `json:"tick,omitempty"`
	Queued        bool             `json:"queued,omitempty"`
}

func validateWorkflowStage(cw *core.CompiledWorkflow, stage string) error {
	if stage == "" {
		return nil
	}
	if _, ok := cw.Stages[stage]; ok {
		return nil
	}
	names := make([]string, 0, len(cw.Stages))
	for n := range cw.Stages {
		names = append(names, n)
	}
	sort.Strings(names)
	return &ExitError{Code: 2, Err: fmt.Errorf("unknown stage %q (configured: %s)", stage, strings.Join(names, ", "))}
}

func (a *App) cmdTaskStage(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task stage", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 2 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task stage <ref> <stage> [--env E] [--tracker TR]")}
	}
	wantStage := strings.TrimSpace(fs.Arg(1))
	if wantStage == "" {
		return &ExitError{Code: 2, Err: errors.New("stage name is empty")}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	if err := validateWorkflowStage(f.Workflow, wantStage); err != nil {
		return err
	}
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	envResolved, ref, err := bindTask(ctx, f.Engine, *envName, ref)
	if err != nil {
		return err
	}
	tr, _ := f.Engine.Tracker(ref.Tracker)
	before, err := tr.ReadTask(ctx, ref)
	if err != nil {
		return err
	}
	res := StageResult{
		Tracker:       before.Tracker,
		ID:            before.ID,
		Title:         before.Title,
		PreviousStage: before.Stage,
		Stage:         before.Stage,
		URL:           before.URL,
	}
	if before.Stage != wantStage {
		surf, _, err := a.resolveSurface(f.Def, surfaceOverride)
		if err != nil {
			return err
		}
		ev := core.Event{
			Key:         core.EffectKey("task.stage", ref.Tracker, ref.ID, wantStage, fmt.Sprint(time.Now().UTC().UnixNano())),
			Kind:        trackerkit.EventStageSetRequested,
			Environment: envResolved,
			Task:        ref,
			At:          time.Now().UTC(),
			Data:        map[string]any{"value": wantStage},
		}
		sub, err := surf.Submit(ctx, f.Def, core.Delivery{Event: ev})
		if err != nil {
			return fmt.Errorf("set stage %q: %w", wantStage, err)
		}
		res.Tick, res.Queued = sub.Tick, sub.Queued
		if after, err := tr.ReadTask(ctx, ref); err == nil {
			res.Stage = after.Stage
			res.Title = after.Title
			res.URL = after.URL
		}
		if res.Queued {
			res.Stage = wantStage // report the stage asked for: the daemon applies it in event order
		}
	}
	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	status := "applied"
	if res.Queued {
		status = "queued: " + queuedNote
	} else if res.PreviousStage == wantStage {
		status = "unchanged"
	}
	fmt.Fprintf(a.Stdout, "stage %s:%s %s -> %s (%s)\n", res.Tracker, res.ID, res.PreviousStage, res.Stage, status)
	return nil
}
