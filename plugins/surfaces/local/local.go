// Package local is the surface that runs the factory on this machine: a daemon (Start) that
// polls trackers and reconciles tasks, plus a one-shot driver (RunTask). State lives outside the
// checkout in <state>/<factory>/ (owner marker, flock, SQLite journal, run dirs, worktrees).
package local

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/orchestratorkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// Type is the surface type name in factory.yaml.
const Type = "local"

//go:embed doc.md
var doc string

type plugin struct{}

// Plugin registers the "local" surface.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "surface-local" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterSurface(Type, func(name string, cfg core.SurfaceConfig, reg *core.Registry) (core.Surface, error) {
		return New(name, cfg, reg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindSurface, Name: Type, ConfigPath: "factory.yaml: surfaces.<name>",
		Summary: "runs the factory on this machine: daemon, one-shot runs, SQLite journal", Doc: doc,
	})
	return nil
}

// Surface is the local surface: the orchestrator runtime, hosted in a detached process on this
// machine with its state in the user's state directory.
type Surface struct {
	*orchestratorkit.Runtime
	name string
	cfg  orchestratorkit.Config
	reg  *core.Registry
}

var (
	_ runtimekit.ExecutorSurface = (*Surface)(nil)
	_ runtimekit.TaskWorkSurface = (*Surface)(nil)
)

// New builds a local surface bound to the registry that supplies trackers, VCS, executors and agents.
func New(name string, cfg core.SurfaceConfig, reg *core.Registry) (*Surface, error) {
	if reg == nil {
		return nil, errors.New("local surface needs a registry")
	}
	c := orchestratorkit.Config{SurfaceConfig: cfg}
	if err := cfg.Decode(&c); err != nil {
		return nil, fmt.Errorf("surface %q: %w", name, err)
	}
	rt, err := orchestratorkit.New(orchestratorkit.Options{
		Name: name, Config: c, Registry: reg,
		DefaultExecutorType: "worktree",
	})
	if err != nil {
		return nil, err
	}
	return &Surface{Runtime: rt, name: name, cfg: c, reg: reg}, nil
}

func (s *Surface) Name() string { return s.name }

func stageNames(cw *core.CompiledWorkflow) []string {
	names := make([]string, 0, len(cw.Stages))
	for n := range cw.Stages {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Plan validates the definition and reports what Apply would do. It writes nothing.
func (s *Surface) Plan(ctx context.Context, def core.Definition) (core.Plan, error) {
	cw, err := s.Validate(def)
	if err != nil {
		return core.Plan{}, err
	}
	sd, err := s.StateDir(def)
	if err != nil {
		return core.Plan{}, err
	}
	plan := core.Plan{Surface: s.name}
	add := func(action, kind, name, detail string) {
		plan.Items = append(plan.Items, core.PlanItem{Action: action, Kind: kind, Name: name, Detail: detail})
	}
	if owner, err := sd.ReadOwner(); err == nil {
		if want := statekit.OwnerID(def.Dir); owner != want {
			return core.Plan{}, fmt.Errorf("state directory %s is owned by %q, not %q", sd.Root(), owner, want)
		}
		add("noop", "state-dir", sd.Root(), "owner "+owner)
	} else {
		add("create", "state-dir", sd.Root(), "owner "+statekit.OwnerID(def.Dir))
	}
	journalPath := sd.File(statekit.DefaultJournalFile)
	if fileExists(journalPath) {
		add("noop", "journal", journalPath, "")
	} else {
		add("create", "journal", journalPath, "")
	}
	eng, err := core.NewEngine(cw, s.reg, core.EngineOptions{})
	if err != nil {
		return core.Plan{}, err
	}
	defer eng.Close()
	for _, n := range eng.TrackerNames() {
		add("update", "tracker-stages", n, strings.Join(stageNames(cw), ","))
	}
	pinned := 0
	for _, sk := range runtimekit.Config(def).Skills {
		if sk.SHA256 != "" {
			pinned++
		}
	}
	add("noop", "skills", "checksums", fmt.Sprintf("%d pinned skill(s) verified", pinned))
	return plan, nil
}

// Apply claims the state directory, creates the journal and ensures the stages on every tracker.
func (s *Surface) Apply(ctx context.Context, def core.Definition, plan core.Plan) error {
	cw, err := s.Validate(def)
	if err != nil {
		return err
	}
	sd, err := s.StateDir(def)
	if err != nil {
		return err
	}
	if err := sd.Init(statekit.OwnerID(def.Dir)); err != nil {
		return err
	}
	j, err := s.OpenJournal(sd)
	if err != nil {
		return err
	}
	if err := j.Close(); err != nil {
		return err
	}
	eng, err := core.NewEngine(cw, s.reg, core.EngineOptions{})
	if err != nil {
		return err
	}
	defer eng.Close()
	for _, n := range eng.TrackerNames() {
		tr, _ := eng.Tracker(n)
		if err := tr.EnsureStages(ctx, stageNames(cw)); err != nil {
			return fmt.Errorf("ensure stages on tracker %q: %w", n, err)
		}
	}
	return nil
}

// Remove stops a running loop, deletes workspaces and containers, and keeps the journal and
// logs unless purge is set (which deletes the whole state directory).
func (s *Surface) Remove(ctx context.Context, def core.Definition, purge bool) error {
	sd, err := s.StateDir(def)
	if err != nil {
		return err
	}
	if !fileExists(sd.Root()) {
		return nil
	}
	if _, running := sd.ReadLockPID(); running {
		if err := s.Stop(ctx, def, false); err != nil {
			return err
		}
		if !waitUnlocked(ctx, sd, 10*time.Second) {
			if err := s.Stop(ctx, def, true); err != nil {
				return err
			}
			if !waitUnlocked(ctx, sd, 5*time.Second) {
				return errors.New("the running factory did not stop")
			}
		}
	}
	var errs []error
	if fileExists(sd.File(statekit.DefaultJournalFile)) {
		if j, err := s.OpenJournal(sd); err == nil {
			if runs, err := j.ListActiveRuns(ctx); err == nil {
				for _, r := range runs {
					_ = j.FinishRun(ctx, r.RunID, core.RunStateLost, "", "factory removed")
				}
			}
			j.Close()
		}
	}
	errs = append(errs, s.CleanExecutor(ctx, def))
	wm := common.ManagerFor(sd.Root(), s.cfg.WorktreeRoot)
	root := wm.FactoryRoot(def.Factory.Name)
	var protected map[string]bool
	if !purge {
		protected = sd.LeasedWorktreeRoots()
	}
	if entries, err := os.ReadDir(root); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				dir := filepath.Join(root, e.Name())
				if protected[filepath.Clean(dir)] {
					continue
				}
				errs = append(errs, wm.Teardown(ctx, runtimekit.Workspace{RootDir: dir}))
			}
		}
		_ = os.Remove(root) // fails when a workspace is left
	}
	if purge {
		errs = append(errs, os.RemoveAll(sd.Root()))
	} else {
		errs = append(errs, os.RemoveAll(filepath.Join(sd.Root(), "runs")))
	}
	return errors.Join(errs...)
}

// Status reports the owner, daemon PID and the active runs in the journal.
func (s *Surface) Status(ctx context.Context, def core.Definition) (core.SurfaceStatus, error) {
	return s.LoopStatus(ctx, def)
}

func waitUnlocked(ctx context.Context, sd *statekit.StateDir, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if _, ok := sd.ReadLockPID(); !ok {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
	return false
}
