package cli

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/workspacekit"
)

func (a *App) resolveSurface(def core.Definition, override string) (core.Surface, string, error) {
	name, sc := resolveSurfaceConfig(def, override)
	surf, err := a.Reg.NewSurface(name, sc)
	if err != nil {
		return nil, name, err
	}
	return surf, name, nil
}

// openJournal opens the journal plugin the factory's surface declares when its
// storage already exists; the UI and read commands never create one.
func (a *App) openJournal(def core.Definition, sd *statekit.StateDir) (runJournal, error) {
	surf, _, err := a.resolveSurface(def, "")
	if err != nil {
		return nil, err
	}
	_, sc := resolveSurfaceConfig(def, "")
	return a.openExistingJournal(surf, sc, nil, sd)
}

// runJournal is an opened journal that also keeps runs.
type runJournal interface {
	core.DeliveryJournal
	runtimekit.RunStore
}

// openedFactory is the canonical loaded handle for one factory directory + effective surface,
// unifying Definition, CompiledWorkflow, SurfaceConfig, Engine, StateDir, Journal, and Workspace Manager.
type openedFactory struct {
	Def         core.Definition
	Workflow    *core.CompiledWorkflow
	SurfaceName string
	SurfaceCfg  core.SurfaceConfig
	Surface     core.Surface // nil when the surface type is not registered
	Engine      *core.Engine
	StateDir    *statekit.StateDir
	Workspaces  *workspacekit.Manager
	Journal     runJournal
	observer    core.Observer
	statsCloser io.Closer
}

func (f *openedFactory) Close(ctx context.Context) {
	if f == nil {
		return
	}
	if f.Engine != nil {
		_ = f.Engine.Close()
		f.Engine = nil
	}
	if f.statsCloser != nil {
		_ = f.statsCloser.Close()
		f.statsCloser = nil
	}
	if f.Journal != nil {
		_ = f.Journal.Close()
		f.Journal = nil
	}
	if f.observer != nil {
		_ = core.CloseObserver(ctx, f.observer)
		f.observer = nil
	}
}

func (f *openedFactory) Reader() *ui.Reader {
	return ui.NewReader(ui.Options{
		Engine:   f.Engine,
		Journal:  f.Journal,
		StateDir: f.StateDir,
	})
}

// surfaceKeys are the surfaces.<name> keys the CLI reads to reach the worktrees and journal a
// surface keeps in the state directory.
type surfaceKeys struct {
	WorktreeRoot string         `yaml:"worktree_root,omitempty"`
	Extra        map[string]any `yaml:"extra,omitempty"`
}

func resolveSurfaceConfig(def core.Definition, override string) (string, core.SurfaceConfig) {
	name := override
	if name == "" {
		name = def.Factory.Surface
	}
	if name == "" {
		name = "local"
	}
	sc, ok := def.Factory.Surfaces[name]
	if !ok {
		sc = core.SurfaceConfig{Type: name}
	}
	if sc.Type == "" {
		sc.Type = name
	}
	return name, sc
}

// openFactory loads def, compiles workflow, constructs the Engine, resolves effective surface
// config (honoring --surface), and opens the journal if it already exists.
func (a *App) openFactory(ctx context.Context, dir, surfaceOverride string) (*openedFactory, error) {
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return nil, err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return nil, err
	}
	return a.openCompiledFactory(ctx, cw, surfaceOverride)
}

func (a *App) openCompiledFactory(ctx context.Context, cw *core.CompiledWorkflow, surfaceOverride string) (_ *openedFactory, err error) {
	def := cw.Definition
	surfName, surfCfg := resolveSurfaceConfig(def, surfaceOverride)
	var keys surfaceKeys
	if err := surfCfg.Decode(&keys); err != nil {
		return nil, fmt.Errorf("surface %q: %w", surfName, err)
	}
	f := &openedFactory{
		Def:         def,
		Workflow:    cw,
		SurfaceName: surfName,
		SurfaceCfg:  surfCfg,
	}
	defer func() {
		if err != nil {
			f.Close(ctx)
		}
	}()
	var surf core.Surface
	if a.Reg.HasSurface(surfCfg.Type) {
		surf, err = a.Reg.NewSurface(surfName, surfCfg)
		if err != nil {
			return nil, err
		}
		f.Surface = surf
	}
	if sd, err := statekit.NewStateDir(def.Factory.Name); err == nil {
		f.StateDir = sd
		f.Workspaces = workspacekit.New(sd, keys.WorktreeRoot)
		if j, err := a.openExistingJournal(surf, surfCfg, keys.Extra, sd); err == nil {
			f.Journal = j
		}
	}
	var stats core.RunStatsProvider
	if provider, ok := surf.(runtimekit.RunStatsSurface); ok {
		stats, f.statsCloser, err = provider.OpenRunStats(ctx, cw, f.Journal)
		if err != nil {
			return nil, err
		}
	}
	f.observer, err = observerkit.Open(ctx, def, a.Reg)
	if err != nil {
		return nil, err
	}
	f.Engine, err = core.NewEngine(cw, a.Reg, core.EngineOptions{RunStats: stats, Observer: f.observer})
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (a *App) openExistingJournal(surf core.Surface, surfCfg core.SurfaceConfig, extra map[string]any, sd *statekit.StateDir) (runJournal, error) {
	kind := surfCfg.Journal
	if kind == "" {
		if js, ok := surf.(core.JournalSurface); ok {
			kind = js.DefaultJournal()
		}
	}
	if kind == "" || kind == "none" {
		return nil, os.ErrNotExist
	}
	p := sd.File(statekit.DefaultJournalFile)
	if _, err := os.Stat(p); err != nil {
		return nil, err
	}
	j, err := a.Reg.NewJournal(kind, core.JournalConfig{Path: p, Extra: extra})
	if err != nil {
		return nil, err
	}
	rj, ok := j.(runJournal)
	if !ok {
		_ = j.Close()
		return nil, fmt.Errorf("journal %q keeps no runs", kind)
	}
	return rj, nil
}
