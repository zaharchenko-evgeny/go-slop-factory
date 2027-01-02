// Package kittest is the shared fixture for agent runs: a small team checkout, a writable project
// and a read-only sibling under test-owned temporary storage, driven through the orchestrator
// runtime with a fake tracker, a fake question channel and one roleless executable. A test uses it
// to check what a run leaves behind in a checkout, and which outcome the engine applies.
package kittest

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/agents"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/ask"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/worktree"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/localgit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/orchestratorkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/sqlite"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// SurfaceType is the surface type the fixture registers, so validation and placement run against
// the orchestrator runtime without binding the fixture to a hosting surface.
const SurfaceType = "kittest"

// Fixture is one test-owned team checkout plus a writable project and a read-only sibling.
type Fixture struct {
	T       testing.TB
	Root    string // fixture-owned temporary storage
	TeamDir string // team checkout: the definition, never written by a run
	Project string // project checkout, the writable repo's native clone
	Sibling string // read-only sibling's native clone
	VCSDir  string // bare repos the executor prepares workspaces from
	TmpDir  string // the agent's TMPDIR; empty after a run
	Tracker *FakeTracker
	Channel *FakeChannel
	Def     core.Definition
	Reg     *core.Registry
	Surf    core.Surface

	outcomes string
	mu       sync.Mutex
	runs     map[core.RunID]*checkouts // what each run left in the checkouts it worked in
}

// checkouts is one run's before and after view of the checkouts it worked in.
type checkouts struct {
	before, after map[string]Snapshot
	errs          []string
}

// New builds the fixture. Everything it creates lives under one temporary root that the test's
// cleanup removes.
// teamFS carries the team definition, so the fixture works from any package: go test runs each
// test in its own directory, and a path relative to the working directory only exists in this one.
//
//go:embed testdata/team
var teamFS embed.FS

func New(t testing.TB) *Fixture {
	t.Helper()
	// A short root keeps the ask socket's path under the unix socket limit, which a nested
	// testing.TempDir() path breaks.
	root, err := os.MkdirTemp("", "k")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	f := &Fixture{T: t, Root: root, VCSDir: filepath.Join(root, "vcs"), TmpDir: filepath.Join(root, "tmp"), runs: map[core.RunID]*checkouts{}}
	f.outcomes = filepath.Join(root, "outcomes")
	for _, dir := range []string{f.VCSDir, f.TmpDir, f.outcomes} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FACTORY_STATE", filepath.Join(root, "state"))
	t.Setenv("TMPDIR", f.TmpDir)
	t.Setenv("KITTEST_OUTCOMES", f.outcomes)

	project, sibling := SeedRepo(t, f.VCSDir, "project", map[string]string{
		".gitignore": "*.log\n",
		"README.md":  "project readme\n",
		"app.txt":    "package main\n",
	}), SeedRepo(t, f.VCSDir, "sibling", map[string]string{"README.md": "sibling readme\n"})

	f.Project, f.Sibling = f.clone(project, "project"), f.clone(sibling, "sibling")
	if err := os.WriteFile(filepath.Join(f.Project, "ignored.log"), []byte("ignored\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	Git(t, f.Project, "config", "--local", "user.email", "fixture@example.invalid")

	f.TeamDir = filepath.Join(root, "team")
	copyEmbeddedDir(t, teamFS, "testdata/team", f.TeamDir)
	f.fillTeam(filepath.Join(f.TeamDir, "factory.yaml"), map[string]string{"__PROJECT__": project, "__SIBLING__": sibling, "__VCS_DIR__": f.VCSDir})
	Git(t, f.TeamDir, "init", "-b", "main")
	Git(t, f.TeamDir, "config", "--local", "user.email", "fixture@example.invalid")
	Git(t, f.TeamDir, "add", ".")
	Git(t, f.TeamDir, "commit", "-m", "team definition")

	f.Tracker = NewFakeTracker("tasks", "T-1", "Add a feature", "in-dev")
	f.Channel = &FakeChannel{}
	reg := newRegistry(f)
	def, err := core.LoadDefinition(f.TeamDir)
	if err != nil {
		t.Fatal(err)
	}
	surf, err := reg.NewSurface(SurfaceType, def.Factory.Surfaces[SurfaceType])
	if err != nil {
		t.Fatal(err)
	}
	f.Def, f.Reg, f.Surf = def, reg, surf
	return f
}

// Report records the outcome the roleless executable reports for node, and whether the run may
// edit the writable project on that node.
func (f *Fixture) Report(node, outcome string, edit bool) {
	f.T.Helper()
	if err := os.WriteFile(filepath.Join(f.outcomes, node), []byte(outcome), 0o644); err != nil {
		f.T.Fatal(err)
	}
	marker := filepath.Join(f.outcomes, node+".edit")
	if !edit {
		_ = os.Remove(marker)
		return
	}
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		f.T.Fatal(err)
	}
}

// Run drives the fixture task until it reaches a stage no node starts in, and returns the error.
func (f *Fixture) Run() error {
	f.T.Helper()
	_, err := f.Surf.RunTask(context.Background(), f.Def, f.Tracker.Ref(), core.RunOpts{})
	return err
}

// EditLog returns what the roleless executable recorded about its workspace edit for node.
func (f *Fixture) EditLog(node string) string {
	f.T.Helper()
	raw, err := os.ReadFile(filepath.Join(f.outcomes, node+".edit.log"))
	if err != nil {
		f.T.Fatalf("read edit log of node %q: %v", node, err)
	}
	return string(raw)
}

// Validate compiles the fixture definition and runs every load-time check.
func (f *Fixture) Validate() (*core.CompiledWorkflow, error) {
	f.T.Helper()
	cw, err := core.Compile(f.Def, f.Reg)
	if err != nil {
		return nil, err
	}
	return cw, errors.Join(core.ValidateAgainstRegistry(cw, f.Reg, SurfaceType)...)
}

// EmptyTmp fails when the agent left anything in the fixture's TMPDIR.
func (f *Fixture) EmptyTmp() []string {
	f.T.Helper()
	entries, err := os.ReadDir(f.TmpDir)
	if err != nil {
		f.T.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// newRegistry registers the plugins the fixture's definition needs, the fake adapters and a surface
// that hosts the orchestrator runtime.
func newRegistry(f *Fixture) *core.Registry {
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{
		trackerkit.Plugin(), vcs.Plugin(), localgit.Plugin(), runtimekit.Plugin(),
		agents.Plugin(), executors.Plugin(), sqlite.Plugin(), ask.Plugin(), notifications.Plugin(),
	} {
		if err := reg.Register(p); err != nil {
			f.T.Fatal(err)
		}
	}
	reg.RegisterTracker("fake", func(string, core.ProviderConfig) (core.Tracker, error) { return f.Tracker, nil })
	runtimekit.RegisterExecutor(reg, observedType, func(name string, cfg runtimekit.ExecutorConfig) (runtimekit.Executor, error) {
		ex, err := worktree.New(name, cfg)
		if err != nil {
			return nil, err
		}
		return &observing{Executor: ex, f: f}, nil
	})
	notifications.RegisterChannel(reg, f.Channel.Name(), func(string, map[string]any) (notifications.Channel, error) {
		return f.Channel, nil
	})
	reg.RegisterSurface(SurfaceType, func(name string, cfg core.SurfaceConfig, reg *core.Registry) (core.Surface, error) {
		return newSurface(name, cfg, reg)
	})
	return reg
}

// surface hosts the orchestrator runtime; a hosting surface supplies only lifecycle plumbing.
type surface struct {
	*orchestratorkit.Runtime
	name string
}

func newSurface(name string, cfg core.SurfaceConfig, reg *core.Registry) (*surface, error) {
	c := orchestratorkit.Config{SurfaceConfig: cfg}
	if err := cfg.Decode(&c); err != nil {
		return nil, fmt.Errorf("surface %q: %w", name, err)
	}
	rt, err := orchestratorkit.New(orchestratorkit.Options{
		Name: name, Config: c, Registry: reg, DefaultExecutorType: "worktree",
		Logf: func(string, ...any) {},
	})
	if err != nil {
		return nil, err
	}
	return &surface{Runtime: rt, name: name}, nil
}

func (s *surface) Name() string { return s.name }
func (s *surface) Plan(context.Context, core.Definition) (core.Plan, error) {
	return core.Plan{Surface: s.name}, nil
}
func (s *surface) Apply(context.Context, core.Definition, core.Plan) error { return nil }
func (s *surface) Remove(context.Context, core.Definition, bool) error     { return nil }
func (s *surface) Start(ctx context.Context, def core.Definition, opts core.StartOpts) error {
	return s.Serve(ctx, def, opts)
}
func (s *surface) Stop(context.Context, core.Definition, bool) error { return nil }
func (s *surface) Status(ctx context.Context, def core.Definition) (core.SurfaceStatus, error) {
	return s.LoopStatus(ctx, def)
}
