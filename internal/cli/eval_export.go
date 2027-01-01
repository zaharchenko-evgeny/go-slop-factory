package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/evalkit"
)

func (a *App) cmdEvalExport(ctx context.Context, dir string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("eval export", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	evalName := fs.String("evaluator", "", "evaluator name from factory.yaml")
	force := fs.Bool("force", false, "run even when the evaluator is disabled in factory.yaml")
	outDir := fs.String("out", "", "output directory for exported evaluation tasks")
	tasksFile := fs.String("tasks-file", "", "optional JSON file of []evalkit.EvalTaskSpec")
	minFixRounds := fs.Int("min-fix-rounds", 0, "only export journaled tasks with at least N fix rounds")
	limit := fs.Int("limit", 1000, "maximum journal runs to scan")
	localJSON := fs.Bool("json", false, "output JSON")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	jsonOut = jsonOut || *localJSON
	if *outDir == "" {
		return &ExitError{Code: 2, Err: errors.New("eval export requires --out DIR")}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	_, _, ev, err := a.resolveEvaluator(ctx, def, *evalName, *force)
	if err != nil {
		return err
	}

	var specs []evalkit.EvalTaskSpec
	if *tasksFile != "" {
		raw, err := os.ReadFile(*tasksFile)
		if err != nil {
			return fmt.Errorf("read --tasks-file: %w", err)
		}
		if err := json.Unmarshal(raw, &specs); err != nil {
			return fmt.Errorf("parse --tasks-file: %w", err)
		}
	} else {
		specs, err = a.harvestTasksFromJournal(ctx, def, *minFixRounds, *limit)
		if err != nil {
			return err
		}
	}
	dirs, err := ev.ExportTasks(ctx, *outDir, specs)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, map[string]any{"evaluator": ev.Name(), "exported": dirs})
	}
	for _, d := range dirs {
		fmt.Fprintf(a.Stdout, "exported %s\n", d)
	}
	return nil
}
