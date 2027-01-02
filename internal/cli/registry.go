package cli

import (
	"context"
	"errors"
	"flag"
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
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func factoryRecordFromDef(def core.Definition) state.FactoryRecord {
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
	sort.Strings(surfaces)
	return state.FactoryRecord{
		Name:           def.Factory.Name,
		Description:    def.Factory.Description,
		Dir:            def.HomeDir(),
		DefaultSurface: defSurf,
		Surfaces:       surfaces,
	}
}

func (a *App) registerDefinition(def core.Definition) error {
	path, err := state.RegistryPath()
	if err != nil {
		return err
	}
	return state.UpsertFactory(path, factoryRecordFromDef(def))
}

// refreshFactoryRecord fills description and surfaces from factory.yaml on disk when readable.
func (a *App) refreshFactoryRecord(rec state.FactoryRecord) state.FactoryRecord {
	if rec.Dir == "" {
		return rec
	}
	def, err := plugins.LoadDefinition(a.Reg, rec.Dir)
	if err != nil {
		return rec
	}
	fresh := factoryRecordFromDef(def)
	fresh.Name = rec.Name
	fresh.Dir = rec.Dir
	fresh.UpdatedAt = rec.UpdatedAt
	return fresh
}

func resolveFactoryDir(dirFlag, factoryName string, dirExplicit bool) (string, error) {
	if factoryName == "" {
		return dirFlag, nil
	}
	if dirExplicit {
		return "", &ExitError{Code: 2, Err: errors.New("cannot use both -C and -F")}
	}
	path, err := state.RegistryPath()
	if err != nil {
		return "", err
	}
	reg, err := state.LoadRegistry(path)
	if err != nil {
		return "", err
	}
	rec, ok := reg.Factories[factoryName]
	if !ok {
		return "", unknownFactoryError(reg, factoryName)
	}
	return rec.Dir, nil
}

// unknownFactoryError is the one message for a name that the registry does not hold.
func unknownFactoryError(reg state.RegistryFile, name string) error {
	names := make([]string, 0, len(reg.Factories))
	for n := range reg.Factories {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown factory %q (no factories registered; run 'factory registry add <dir>')", name)}
	}
	return &ExitError{Code: 2, Err: fmt.Errorf("unknown factory %q (registered: %s)", name, strings.Join(names, ", "))}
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
		def, err := plugins.LoadDefinition(a.Reg, args[1])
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
	for n, r := range reg.Factories {
		reg.Factories[n] = a.refreshFactoryRecord(r)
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
		if r.Description != "" {
			fmt.Fprintf(a.Stdout, "%s\tsurface=%s\tdir=%s\tdescription=%s\n", r.Name, r.DefaultSurface, r.Dir, r.Description)
		} else {
			fmt.Fprintf(a.Stdout, "%s\tsurface=%s\tdir=%s\n", r.Name, r.DefaultSurface, r.Dir)
		}
	}
	return nil
}

// cmdOverview reports the registry; --only (repeatable or comma-separated) and -F narrow it to chosen factories.
func (a *App) cmdOverview(ctx context.Context, dir, surfaceOverride, factoryName string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("overview", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	var only stringSliceFlag
	fs.Var(&only, "only", "report only these registered factories (repeatable or comma-separated)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() > 0 {
		return &ExitError{Code: 2, Err: fmt.Errorf("unexpected overview argument %q", fs.Arg(0))}
	}
	records, err := a.overviewRecords(dir, factoryName, only)
	if err != nil {
		return err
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
		costPart := ""
		if f.CostUSD > 0 {
			costPart = fmt.Sprintf(" cost=$%.2f", f.CostUSD)
		}
		fmt.Fprintf(a.Stdout, "%s [%s] %s | tasks=%d overdue=%d%s\n",
			f.Name, f.Surface, stateLabel, f.Tasks.Total, f.Tasks.Overdue, costPart)
	}
	return nil
}

// overviewRecords returns the registered factories that only and factoryName choose, or all of them. With
// an empty registry it is the one in dir.
func (a *App) overviewRecords(dir, factoryName string, only []string) ([]state.FactoryRecord, error) {
	want := map[string]bool{}
	for _, v := range only {
		for _, name := range strings.Split(v, ",") {
			if name = strings.TrimSpace(name); name != "" {
				want[name] = true
			}
		}
	}
	if factoryName != "" {
		want[factoryName] = true
	}
	path, err := state.RegistryPath()
	if err != nil {
		return nil, err
	}
	reg, err := state.LoadRegistry(path)
	if err != nil {
		return nil, err
	}
	for name := range want {
		if _, ok := reg.Factories[name]; !ok {
			return nil, unknownFactoryError(reg, name)
		}
	}
	records := make([]state.FactoryRecord, 0, len(reg.Factories))
	for name, rec := range reg.Factories {
		if len(want) > 0 && !want[name] {
			continue
		}
		records = append(records, a.refreshFactoryRecord(rec))
	}
	if len(records) == 0 {
		if def, err := plugins.LoadDefinition(a.Reg, dir); err == nil {
			records = append(records, factoryRecordFromDef(def))
		}
	}
	return records, nil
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
			Name:        rec.Name,
			Description: rec.Description,
			Dir:         rec.Dir,
			Surface:     surfName,
			Load: func(ctx context.Context) (core.SurfaceStatus, ui.TasksInfo, error) {
				return a.loadFactorySnapshot(ctx, rec.Dir, surfaceOverride)
			},
		})
	}
	return inputs
}

func (a *App) loadFactorySnapshot(ctx context.Context, dir, surfaceOverride string) (core.SurfaceStatus, ui.TasksInfo, error) {
	if def, err := plugins.LoadDefinition(a.Reg, dir); err == nil {
		if surf, _, err := a.resolveSurface(def, surfaceOverride); err == nil {
			if remote, ok := surf.(runtimekit.RemoteSurface); ok {
				if st, tasks, handled, err := remoteSnapshot(ctx, def, surf, remote); handled {
					return st, tasks, err
				}
			}
		}
	}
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
	if def, err := plugins.LoadDefinition(a.Reg, abs); err == nil {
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
