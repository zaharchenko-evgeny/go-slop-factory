package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
)

func (a *App) registerDefinition(def core.Definition) error {
	path, err := state.RegistryPath()
	if err != nil {
		return err
	}
	surfaces := make([]string, 0, len(def.Factory.Surfaces))
	for name := range def.Factory.Surfaces {
		surfaces = append(surfaces, name)
	}
	defSurf := def.Factory.Surface
	if defSurf == "" {
		defSurf = "local"
	}
	if len(surfaces) == 0 {
		surfaces = []string{defSurf}
	}
	return state.UpsertFactory(path, state.FactoryRecord{
		Name:           def.Factory.Name,
		Dir:            def.Dir,
		DefaultSurface: defSurf,
		Surfaces:       surfaces,
	})
}

func (a *App) cmdRegistry(args []string, jsonOut bool) error {
	if len(args) == 0 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory registry <list|add <dir>|remove <name>>")}
	}
	path, err := state.RegistryPath()
	if err != nil {
		return err
	}
	switch args[0] {
	case "list":
		return a.printRegistryList(path, jsonOut)
	case "add":
		if len(args) < 2 {
			return &ExitError{Code: 2, Err: errors.New("usage: factory registry add <dir>")}
		}
		def, err := plugins.LoadDefinition(args[1])
		if err != nil {
			return err
		}
		if err := a.registerDefinition(def); err != nil {
			return err
		}
		if jsonOut {
			reg, err := state.LoadRegistry(path)
			if err != nil {
				return err
			}
			return writeJSON(a.Stdout, reg.Factories[def.Factory.Name])
		}
		fmt.Fprintf(a.Stdout, "registered %s (%s)\n", def.Factory.Name, def.Dir)
		return nil
	case "remove":
		if len(args) < 2 {
			return &ExitError{Code: 2, Err: errors.New("usage: factory registry remove <name>")}
		}
		if err := state.RemoveFactory(path, args[1]); err != nil {
			return err
		}
		if jsonOut {
			return writeJSON(a.Stdout, map[string]any{"removed": args[1]})
		}
		fmt.Fprintf(a.Stdout, "removed %s\n", args[1])
		return nil
	default:
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown registry subcommand %q (want list, add, remove)", args[0])}
	}
}

// printRegistryList writes the registered factories as JSON, or as one line each.
func (a *App) printRegistryList(path string, jsonOut bool) error {
	reg, err := state.LoadRegistry(path)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, reg)
	}
	if len(reg.Factories) == 0 {
		fmt.Fprintln(a.Stdout, "no registered factories")
		return nil
	}
	names := make([]string, 0, len(reg.Factories))
	for n := range reg.Factories {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		r := reg.Factories[n]
		fmt.Fprintf(a.Stdout, "%s\tsurface=%s\tdir=%s\n", r.Name, r.DefaultSurface, r.Dir)
	}
	return nil
}

func (a *App) cmdOverview(ctx context.Context, dir, surfaceOverride string, jsonOut bool) error {
	path, err := state.RegistryPath()
	if err != nil {
		return err
	}
	reg, err := state.LoadRegistry(path)
	if err != nil {
		return err
	}
	records := make([]state.FactoryRecord, 0, len(reg.Factories))
	for _, rec := range reg.Factories {
		records = append(records, rec)
	}
	if len(records) == 0 {
		if def, err := plugins.LoadDefinition(dir); err == nil {
			surf := def.Factory.Surface
			if surf == "" {
				surf = "local"
			}
			records = append(records, state.FactoryRecord{
				Name:           def.Factory.Name,
				Dir:            def.Dir,
				DefaultSurface: surf,
			})
		}
	}

	inputs := a.overviewInputs(records, surfaceOverride)
	ov := ui.CollectOverview(ctx, func() time.Time { return time.Now().UTC() }, inputs)
	if jsonOut {
		return writeJSON(a.Stdout, ov)
	}
	if len(ov.Factories) == 0 {
		fmt.Fprintln(a.Stdout, "no factories found")
		return nil
	}
	for _, f := range ov.Factories {
		stateLabel := "stopped"
		if f.Error != "" {
			stateLabel = "error: " + f.Error
		} else if f.Status.Running {
			stateLabel = fmt.Sprintf("running (active_runs=%d)", f.Status.ActiveRuns)
		} else if f.Status.Deployed {
			stateLabel = "deployed"
		}
		fmt.Fprintf(a.Stdout, "%s [%s] %s | tasks=%d overdue=%d\n",
			f.Name, f.Surface, stateLabel, f.Tasks.Total, f.Tasks.Overdue)
	}
	return nil
}

// overviewInputs makes one overview input per factory record, loading each through the surface.
func (a *App) overviewInputs(records []state.FactoryRecord, surfaceOverride string) []ui.OverviewInput {
	inputs := make([]ui.OverviewInput, 0, len(records))
	for _, rec := range records {
		rec := rec
		surfName := surfaceOverride
		if surfName == "" {
			surfName = rec.DefaultSurface
		}
		if surfName == "" {
			surfName = "local"
		}
		inputs = append(inputs, ui.OverviewInput{
			Name:    rec.Name,
			Dir:     rec.Dir,
			Surface: surfName,
			Load: func(ctx context.Context) (core.SurfaceStatus, ui.TasksInfo, error) {
				return a.loadFactorySnapshot(ctx, rec.Dir, surfaceOverride)
			},
		})
	}
	return inputs
}

func (a *App) loadFactorySnapshot(ctx context.Context, dir, surfaceOverride string) (core.SurfaceStatus, ui.TasksInfo, error) {
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return core.SurfaceStatus{}, ui.TasksInfo{}, err
	}
	defer f.Close(ctx)
	surf, _, err := a.resolveSurface(f.Def, surfaceOverride)
	if err != nil {
		return core.SurfaceStatus{}, ui.TasksInfo{}, err
	}
	st, err := surf.Status(ctx, f.Def)
	if err != nil {
		return st, ui.TasksInfo{}, err
	}
	tasks, err := f.Reader().Tasks(ctx)
	return st, tasks, err
}

func (a *App) maybeRegisterDir(dir string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return
	}
	if _, err := os.Stat(filepath.Join(abs, "factory.yaml")); err != nil {
		return
	}
	if def, err := plugins.LoadDefinition(abs); err == nil {
		_ = a.registerDefinition(def)
	}
}

func cleanIssueRef(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.LastIndex(s, "/issues/"); idx >= 0 {
		s = s[idx+len("/issues/"):]
		if cut, _, ok := strings.Cut(s, "?"); ok {
			s = cut
		}
		if cut, _, ok := strings.Cut(s, "#"); ok {
			s = cut
		}
		s = strings.TrimRight(s, "/")
	}
	return strings.TrimPrefix(s, "#")
}
