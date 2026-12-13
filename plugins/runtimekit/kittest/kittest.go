// Package kittest is the shared fixture for agent runs: a small team checkout, a writable project
// and a read-only sibling under test-owned temporary storage, driven through the orchestrator
// runtime with a fake tracker, a fake question channel and one roleless executable. A test uses it
// to check what a run leaves behind in a checkout, and which outcome the engine applies.
package kittest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/agents"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/ask"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors"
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
}

// New builds the fixture. Everything it creates lives under one temporary root that the test's
// cleanup removes.
func New(t testing.TB) *Fixture {
	t.Helper()
	// A short root keeps the ask socket's path under the unix socket limit, which a nested
	// testing.TempDir() path breaks.
	root, err := os.MkdirTemp("", "k")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	f := &Fixture{T: t, Root: root, VCSDir: filepath.Join(root, "vcs"), TmpDir: filepath.Join(root, "tmp")}
	f.outcomes = filepath.Join(root, "outcomes")
	for _, dir := range []string{f.VCSDir, f.TmpDir, f.outcomes} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FACTORY_STATE", filepath.Join(root, "state"))
	t.Setenv("TMPDIR", f.TmpDir)
	t.Setenv("KITTEST_OUTCOMES", f.outcomes)

	project, sibling := f.seedRepo("project", map[string]string{
		".gitignore": "*.log\n",
		"README.md":  "project readme\n",
		"app.txt":    "package main\n",
	}), f.seedRepo("sibling", map[string]string{"README.md": "sibling readme\n"})

	f.Project, f.Sibling = f.clone(project, "project"), f.clone(sibling, "sibling")
	if err := os.WriteFile(filepath.Join(f.Project, "ignored.log"), []byte("ignored\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	Git(t, f.Project, "config", "--local", "user.email", "fixture@example.invalid")

	f.TeamDir = filepath.Join(root, "team")
	copyDir(t, filepath.Join("testdata", "team"), f.TeamDir)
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
func (s *surface) Start(ctx context.Context, def core.Definition, _ core.StartOpts) error {
	return s.Serve(ctx, def)
}
func (s *surface) Stop(context.Context, core.Definition, bool) error { return nil }
func (s *surface) Status(ctx context.Context, def core.Definition) (core.SurfaceStatus, error) {
	return s.LoopStatus(ctx, def)
}

// Git runs git in dir and returns its trimmed combined output.
func Git(tb testing.TB, dir string, args ...string) string {
	tb.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		tb.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// BareRepo makes a bare repo named name under baseDir whose main branch holds a README, and
// returns the bare repo's path.
func BareRepo(tb testing.TB, baseDir, name string) string {
	tb.Helper()
	seed := filepath.Join(baseDir, name+"-seed")
	bare := filepath.Join(baseDir, name+".git")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		tb.Fatal(err)
	}
	Git(tb, seed, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte(name+" readme\n"), 0o644); err != nil {
		tb.Fatal(err)
	}
	Git(tb, seed, "add", ".")
	Git(tb, seed, "commit", "-m", "init")
	Git(tb, baseDir, "clone", "--bare", seed, bare)
	return bare
}

// WriteYAML writes v as YAML to path, creating its directory.
func WriteYAML(tb testing.TB, path string, v any) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tb.Fatal(err)
	}
	raw, err := yaml.Marshal(v)
	if err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		tb.Fatal(err)
	}
}

// seedRepo makes a bare repo named name whose main branch holds files, and returns its path.
func (f *Fixture) seedRepo(name string, files map[string]string) string {
	f.T.Helper()
	seed, bare := filepath.Join(f.VCSDir, name+"-seed"), filepath.Join(f.VCSDir, name+".git")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		f.T.Fatal(err)
	}
	Git(f.T, seed, "init", "-b", "main")
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(seed, name), []byte(body), 0o644); err != nil {
			f.T.Fatal(err)
		}
	}
	Git(f.T, seed, "add", ".")
	Git(f.T, seed, "commit", "-m", "init")
	Git(f.T, f.VCSDir, "clone", "--bare", seed, bare)
	return bare
}

func (f *Fixture) clone(bare, name string) string {
	f.T.Helper()
	dir := filepath.Join(f.Root, name)
	Git(f.T, f.Root, "clone", bare, dir)
	return dir
}

// fillTeam replaces the fixture placeholders in the team checkout's factory.yaml.
func (f *Fixture) fillTeam(path string, values map[string]string) {
	f.T.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		f.T.Fatal(err)
	}
	out := string(raw)
	for from, to := range values {
		out = strings.ReplaceAll(out, from, to)
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		f.T.Fatal(err)
	}
}

func copyDir(tb testing.TB, from, to string) {
	tb.Helper()
	err := filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, raw, 0o644)
	})
	if err != nil {
		tb.Fatalf("copy %s: %v", from, err)
	}
}

// Snapshot records what a checkout holds before or after a run: the files on disk, the ignored
// files git reports and the local git configuration.
type Snapshot struct {
	Files   []string
	Ignored []string
	Config  []string
}

// TakeSnapshot records dir. It reads git status and git config, so dir must be a git checkout.
func TakeSnapshot(tb testing.TB, dir string) Snapshot {
	tb.Helper()
	var snap Snapshot
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		snap.Files = append(snap.Files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		tb.Fatalf("snapshot %s: %v", dir, err)
	}
	slices.Sort(snap.Files)
	for _, line := range strings.Split(Git(tb, dir, "status", "--ignored", "--porcelain"), "\n") {
		if p, ok := strings.CutPrefix(line, "!! "); ok {
			snap.Ignored = append(snap.Ignored, strings.TrimSpace(p))
		}
	}
	slices.Sort(snap.Ignored)
	snap.Config = strings.Split(Git(tb, dir, "config", "--list", "--local"), "\n")
	return snap
}

// Diff reports every difference between two snapshots, so a leaked Factory artifact is named
// instead of silently ignored, and so is a temporary write that vanished from git's view.
func (s Snapshot) Diff(after Snapshot) []string {
	var out []string
	for _, p := range after.Files {
		if !slices.Contains(s.Files, p) {
			out = append(out, "added: "+p)
		}
	}
	for _, p := range s.Files {
		if !slices.Contains(after.Files, p) {
			out = append(out, "removed: "+p)
		}
	}
	for _, p := range after.Ignored {
		if !slices.Contains(s.Ignored, p) {
			out = append(out, "ignored: "+p)
		}
	}
	for _, p := range s.Ignored {
		if !slices.Contains(after.Ignored, p) {
			out = append(out, "no longer ignored: "+p)
		}
	}
	for _, c := range after.Config {
		if !slices.Contains(s.Config, c) {
			out = append(out, "git config: "+c)
		}
	}
	for _, c := range s.Config {
		if !slices.Contains(after.Config, c) {
			out = append(out, "git config removed: "+c)
		}
	}
	return out
}
