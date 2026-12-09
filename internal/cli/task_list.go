package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
)

func (a *App) cmdTaskList(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task list", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envFilter := fs.String("env", "", "filter by environment")
	stageFilter := fs.String("stage", "", "filter by stage")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	tasks, err := f.Reader().Tasks(ctx)
	if err != nil {
		return err
	}
	filtered := ui.FilterTasks(tasks, *envFilter, *stageFilter)
	if jsonOut {
		return writeJSON(a.Stdout, filtered)
	}
	for _, g := range filtered.Stages {
		if len(g.Tasks) == 0 {
			continue
		}
		fmt.Fprintf(a.Stdout, "[%s] (%d)\n", g.Stage, len(g.Tasks))
		for _, t := range g.Tasks {
			fmt.Fprintf(a.Stdout, "  %s:%s (%s) %s\n", t.Tracker, t.ID, t.Environment, t.Title)
		}
	}
	return nil
}
