package cli

import (
	"fmt"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/workspace"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
)

// openedFactory is the canonical loaded handle for one factory directory + effective surface,
// unifying Definition, CompiledWorkflow, SurfaceConfig, Engine, StateDir, Journal, and Workspace Manager.
type openedFactory struct {
	Def         core.Definition
	Workflow    *core.CompiledWorkflow
	SurfaceName string
	SurfaceCfg  core.SurfaceConfig
	Engine      *core.Engine
	StateDir    *state.StateDir
	Workspaces  *workspace.Manager
	Journal     core.Journal
}

func (f *openedFactory) Close() {
	if f == nil {
		return
	}
	if f.Journal != nil {
		_ = f.Journal.Close()
		f.Journal = nil
	}
	if f.Engine != nil {
		_ = f.Engine.Close()
		f.Engine = nil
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
// config (honoring --surface), and opens the existing journal read-only if present.
func (a *App) openFactory(dir, surfaceOverride string) (*openedFactory, error) {
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return nil, err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return nil, err
	}
	eng, err := core.NewEngine(cw, a.Reg)
	if err != nil {
		return nil, err
	}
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
		Engine:      eng,
	}
	if sd, err := state.NewStateDir(def.Factory.Name); err == nil {
		f.StateDir = sd
		f.Workspaces = workspace.New(sd, keys.WorktreeRoot)
		if j, err := a.openExistingJournal(surfCfg, keys.Extra, sd); err == nil {
			f.Journal = j
		}
	}
	return f, nil
}

func (a *App) openExistingJournal(surfCfg core.SurfaceConfig, extra map[string]any, sd *state.StateDir) (core.Journal, error) {
	kind := surfCfg.Journal
	if kind == "" {
		if surfCfg.Type == "air" {
			kind = "none"
		} else {
			kind = "sqlite"
		}
	}
	if kind == "none" {
		return nil, os.ErrNotExist
	}
	if _, err := os.Stat(sd.JournalPath()); err != nil {
		return nil, err
	}
	return a.Reg.NewJournal(kind, core.JournalConfig{Path: sd.JournalPath(), Extra: extra})
}
