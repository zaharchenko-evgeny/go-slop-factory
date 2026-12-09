// Package local is the surface that runs the factory on this machine: a daemon (Start) that
// polls trackers and reconciles tasks, plus a one-shot driver (RunTask). State lives outside the
// checkout in <state>/<factory>/ (owner marker, flock, SQLite journal, run dirs, worktrees).
package local

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// Type is the surface type name in factory.yaml.
const Type = "local"

const defaultPollInterval = 30 * time.Second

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
		CapsFunc: func(r *core.Registry) map[string]any {
			return map[string]any{"effects": (&Surface{reg: r}).SupportedEffects()}
		},
	})
	return nil
}

// Config is the local surface's surfaces.<name> block.
type Config struct {
	core.SurfaceConfig `yaml:"-"`
	Executor           string         `yaml:"executor,omitempty"`
	Harness            string         `yaml:"harness,omitempty"`
	MaxParallel        int            `yaml:"max_parallel,omitempty"`
	PollInterval       string         `yaml:"poll_interval,omitempty"`
	WorktreeRoot       string         `yaml:"worktree_root,omitempty"`
	Extra              map[string]any `yaml:"extra,omitempty"`
}

// Surface implements core.Surface on the local machine.
type Surface struct {
	name string
	cfg  Config
	reg  *core.Registry
	logf func(format string, args ...any)
}

var (
	_ core.ExecutorSurface = (*Surface)(nil)
	_ core.JournalSurface  = (*Surface)(nil)
	_ core.HaltSurface     = (*Surface)(nil)
)

// New builds a local surface bound to the registry that supplies trackers, VCS, executors and agents.
func New(name string, cfg core.SurfaceConfig, reg *core.Registry) (*Surface, error) {
	if reg == nil {
		return nil, errors.New("local surface needs a registry")
	}
	c := Config{SurfaceConfig: cfg}
	if err := cfg.Decode(&c); err != nil {
		return nil, fmt.Errorf("surface %q: %w", name, err)
	}
	return &Surface{name: name, cfg: c, reg: reg, logf: func(format string, args ...any) { slog.Warn(fmt.Sprintf(format, args...)) }}, nil
}

func (s *Surface) OpenRunStats(ctx context.Context, cw *core.CompiledWorkflow, journal core.DeliveryJournal) (core.RunStatsProvider, io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if s.cfg.RunStats == "" {
		if !cw.NeedsRunStats() {
			return nil, nil, nil
		}
		stats, _ := journal.(core.RunStatsProvider)
		return stats, nil, nil
	}
	sd, err := s.stateDir(cw.Definition)
	if err != nil {
		return nil, nil, err
	}
	stats, err := s.reg.NewRunStats(s.cfg.RunStats, core.RunStatsConfig{Path: sd.File(statekit.DefaultJournalFile), Extra: s.cfg.Extra})
	if err != nil {
		return nil, nil, err
	}
	closer, _ := stats.(io.Closer)
	return stats, closer, nil
}

func (s *Surface) Name() string { return s.name }

func (s *Surface) ExecutorName() string { return s.cfg.Executor }

func (s *Surface) DefaultExecutorType() string { return "worktree" }

// SupportedEffects lists every standard effect kind: the local surface applies them all.
func (s *Surface) SupportedEffects() []string {
	return s.reg.ListEffectKinds()
}

func stageNames(cw *core.CompiledWorkflow) []string {
	names := make([]string, 0, len(cw.Stages))
	for n := range cw.Stages {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// validate compiles def and runs every load-time check; it returns all problems at once.
func (s *Surface) validate(def core.Definition) (*core.CompiledWorkflow, error) {
	cw, err := core.Compile(def, s.reg)
	if err != nil {
		return nil, err
	}
	errs := core.ValidateAgainstRegistry(cw, s.reg, s.name)
	errs = append(errs, runtimekit.CheckPromptBudgets(def)...)
	errs = append(errs, runtimekit.VerifySkillChecksums(def)...)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return cw, nil
}

// defaultJournal is the journal plugin used when the surface config does not name one.
const defaultJournal = "sqlite"

// DefaultJournal returns the default durable journal plugin name for local surfaces.
func (s *Surface) DefaultJournal() string { return defaultJournal }

// Halt activates the local kill switch in the factory's state directory.
func (s *Surface) Halt(_ context.Context, def core.Definition, state core.HaltState) (core.HaltState, error) {
	sd, err := s.stateDir(def)
	if err != nil {
		return core.HaltState{}, err
	}
	if err := sd.WriteHalt(state); err != nil {
		return core.HaltState{}, err
	}
	return sd.ReadHalt()
}

// Resume clears the local kill switch in the factory's state directory.
func (s *Surface) Resume(_ context.Context, def core.Definition) error {
	sd, err := s.stateDir(def)
	if err != nil {
		return err
	}
	return sd.ClearHalt()
}

// ReadHalt returns the current kill-switch state from the factory's state directory.
func (s *Surface) ReadHalt(_ context.Context, def core.Definition) (core.HaltState, error) {
	sd, err := s.stateDir(def)
	if err != nil {
		return core.HaltState{}, err
	}
	return sd.ReadHalt()
}

// openJournal opens the journal plugin the surface is configured with. The delivery guarantee
// needs a durable journal, so any other journal is refused.
func (s *Surface) openJournal(sd *statekit.StateDir) (journal, error) {
	kind := s.cfg.Journal
	if kind == "" {
		kind = defaultJournal
	}
	j, err := s.reg.NewJournal(kind, core.JournalConfig{Path: sd.File(statekit.DefaultJournalFile), Extra: s.cfg.Extra})
	if err != nil {
		return nil, err
	}
	if !j.Durable() {
		_ = j.Close()
		return nil, fmt.Errorf("surface %q: journal %q stores nothing across restarts, so the local surface cannot keep its delivery guarantee; use journal %q", s.name, kind, defaultJournal)
	}
	lj, ok := j.(journal)
	if !ok {
		_ = j.Close()
		return nil, fmt.Errorf("surface %q: journal %q keeps no runs or run completions, which the local surface needs; use journal %q", s.name, kind, defaultJournal)
	}
	return lj, nil
}

func (s *Surface) stateDir(def core.Definition) (*statekit.StateDir, error) {
	return statekit.NewStateDir(def.Factory.Name)
}

// ownerID identifies who may use the state directory via statekit.OwnerID.
func ownerID(def core.Definition) string {
	return statekit.OwnerID(def.Dir)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Plan validates the definition and reports what Apply would do. It writes nothing.
func (s *Surface) Plan(ctx context.Context, def core.Definition) (core.Plan, error) {
	cw, err := s.validate(def)
	if err != nil {
		return core.Plan{}, err
	}
	sd, err := s.stateDir(def)
	if err != nil {
		return core.Plan{}, err
	}
	plan := core.Plan{Surface: s.name}
	add := func(action, kind, name, detail string) {
		plan.Items = append(plan.Items, core.PlanItem{Action: action, Kind: kind, Name: name, Detail: detail})
	}
	if owner, err := sd.ReadOwner(); err == nil {
		if want := ownerID(def); owner != want {
			return core.Plan{}, fmt.Errorf("state directory %s is owned by %q, not %q", sd.Root(), owner, want)
		}
		add("noop", "state-dir", sd.Root(), "owner "+owner)
	} else {
		add("create", "state-dir", sd.Root(), "owner "+ownerID(def))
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
	for _, sk := range def.Factory.Skills {
		if sk.SHA256 != "" {
			pinned++
		}
	}
	add("noop", "skills", "checksums", fmt.Sprintf("%d pinned skill(s) verified", pinned))
	return plan, nil
}

// Apply claims the state directory, creates the journal and ensures the stages on every tracker.
func (s *Surface) Apply(ctx context.Context, def core.Definition, plan core.Plan) error {
	cw, err := s.validate(def)
	if err != nil {
		return err
	}
	sd, err := s.stateDir(def)
	if err != nil {
		return err
	}
	if err := sd.Init(ownerID(def)); err != nil {
		return err
	}
	j, err := s.openJournal(sd)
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
	sd, err := s.stateDir(def)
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
		if j, err := s.openJournal(sd); err == nil {
			if runs, err := j.ListActiveRuns(ctx); err == nil {
				for _, r := range runs {
					_ = j.FinishRun(ctx, r.RunID, core.RunStateLost, "", "factory removed")
				}
			}
			j.Close()
		}
	}
	errs = append(errs, s.cleanExecutor(ctx, def))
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
				errs = append(errs, wm.Teardown(ctx, core.Workspace{RootDir: dir}))
			}
		}
	}
	if purge {
		errs = append(errs, os.RemoveAll(sd.Root()))
	} else {
		errs = append(errs, os.RemoveAll(filepath.Join(sd.Root(), "runs")))
	}
	return errors.Join(errs...)
}

// cleanExecutor tears down every run the executor still knows about (containers, sandboxes).
func (s *Surface) cleanExecutor(ctx context.Context, def core.Definition) error {
	ex, _, err := s.newExecutor(def)
	if err != nil {
		return err
	}
	ids, err := ex.List(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		errs = append(errs, ex.Teardown(ctx, id))
	}
	return errors.Join(errs...)
}

// newExecutor builds the surface's executor; the factory name labels containers and sandboxes.
func (s *Surface) newExecutor(def core.Definition) (core.Executor, string, error) {
	name := s.cfg.Executor
	cfg := core.ExecutorConfig{Type: "worktree"}
	if name != "" {
		c, ok := def.Factory.Executors[name]
		if !ok {
			return nil, "", fmt.Errorf("surface %q: unknown executor %q", s.name, name)
		}
		cfg = c
	} else {
		name = "worktree"
	}
	ex, err := s.reg.NewExecutor(def.Factory.Name, cfg)
	return ex, name, err
}

// Status reports the owner, daemon PID and the active runs in the journal.
func (s *Surface) Status(ctx context.Context, def core.Definition) (core.SurfaceStatus, error) {
	st := core.SurfaceStatus{Surface: s.name}
	sd, err := s.stateDir(def)
	if err != nil {
		return st, err
	}
	owner, err := sd.ReadOwner()
	if err != nil {
		st.Detail = "not deployed"
		return st, nil
	}
	st.Deployed = true
	st.Detail = "owner " + owner
	if pid, ok := sd.ReadLockPID(); ok {
		st.Running, st.PID = true, pid
	}
	j, err := s.openJournal(sd)
	if err != nil {
		return st, err
	}
	defer j.Close()
	runs, err := j.ListActiveRuns(ctx)
	if err != nil {
		return st, err
	}
	st.ActiveRuns = len(runs)
	return st, nil
}

// RunTask drives one task through the core loop. DryRun decides one tick and applies nothing.
func (s *Surface) RunTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts core.RunOpts) (*core.TickResult, error) {
	cw, err := s.validate(def)
	if err != nil {
		return nil, err
	}
	if opts.DryRun {
		eng, err := core.NewEngine(cw, s.reg, core.EngineOptions{})
		if err != nil {
			return nil, err
		}
		defer eng.Close()
		envName, ref, err := resolveEnv(ctx, eng, ref, opts)
		if err != nil {
			return nil, err
		}
		return dryTick(ctx, eng, envName, ref)
	}
	sd, err := s.stateDir(def)
	if err != nil {
		return nil, err
	}
	if err := sd.Init(ownerID(def)); err != nil {
		return nil, err
	}
	d, err := s.newDriver(ctx, def, cw, sd)
	if err != nil {
		return nil, err
	}
	defer d.close(ctx)
	envName, ref, err := resolveEnv(ctx, d.eng, ref, opts)
	if err != nil {
		return nil, err
	}
	lock, err := sd.AcquireTaskLock(ref.Tracker, ref.ID)
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	if err := d.recoverCompletions(ctx, &ref); err != nil {
		return nil, err
	}
	last, err := d.drivePending(ctx, envName, ref, opts.Step)
	if err != nil {
		return last, err
	}
	res, err := d.drive(ctx, envName, ref, opts.Step, nil)
	return cmp.Or(res, last), err
}

// Submit accepts d durably and applies it under the task lock, or for a taskless d under the state
// lock. When another driver holds that lock, d stays pending and the daemon's next pass applies it.
// A key accepted before is a retry: Submit succeeds and applies nothing.
// Submit launches no agent: when d decided run.start effects it stays pending, and the driver that
// next takes it resumes the stored decision, skips the applied effects and launches the runs.
func (s *Surface) Submit(ctx context.Context, def core.Definition, d core.Delivery) (core.SubmitResult, error) {
	cw, err := s.validate(def)
	if err != nil {
		return core.SubmitResult{}, err
	}
	sd, err := s.stateDir(def)
	if err != nil {
		return core.SubmitResult{}, err
	}
	if err := sd.Init(ownerID(def)); err != nil {
		return core.SubmitResult{}, err
	}
	dr, err := s.newDriver(ctx, def, cw, sd)
	if err != nil {
		return core.SubmitResult{}, err
	}
	defer dr.close(ctx)
	ev := &d.Event
	envName, _, tracker, err := dr.eng.ResolveEnvironment(ctx, ev.Environment, ev.Task.Tracker, ev.Task.ID)
	if err != nil {
		return core.SubmitResult{}, err
	}
	ev.Environment = envName
	if ev.Task.ID != "" {
		ev.Task.Tracker = tracker
	}
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	if fresh, err := dr.dl.Accept(ctx, d); err != nil {
		return core.SubmitResult{}, err
	} else if !fresh {
		return core.SubmitResult{}, nil // a retry of an event accepted before: its first submit owns it
	}
	var lock *statekit.Lock
	if ev.Task.ID != "" {
		lock, err = sd.AcquireTaskLock(ev.Task.Tracker, ev.Task.ID)
	} else {
		lock, err = sd.AcquireLock()
	}
	if err != nil {
		dr.dl.Release(ev.Key)
		if errors.Is(err, statekit.ErrTaskLocked) || errors.Is(err, statekit.ErrLocked) {
			return core.SubmitResult{Queued: true}, nil
		}
		return core.SubmitResult{}, err
	}
	defer lock.Release()
	pr, err := dr.processDelivery(ctx, d, core.ProcessOpts{}, nil)
	if err == nil && len(pr.Starts) > 0 {
		dr.dl.Release(ev.Key)
		return core.SubmitResult{Queued: true, Tick: pr.Tick}, nil
	}
	dr.settle(ctx, ev.Key, err)
	if pr == nil {
		return core.SubmitResult{}, err
	}
	return core.SubmitResult{Tick: pr.Tick}, err
}

// resolveEnv binds the task to its environment and tracker through the engine.
func resolveEnv(ctx context.Context, eng *core.Engine, ref core.TaskRef, opts core.RunOpts) (string, core.TaskRef, error) {
	envName, _, tracker, err := eng.ResolveEnvironment(ctx, opts.Environment, ref.Tracker, ref.ID)
	if err != nil {
		return "", ref, err
	}
	ref.Tracker = tracker
	return envName, ref, nil
}

// dryTick decides the first probe event that yields effects, applying none.
func dryTick(ctx context.Context, eng *core.Engine, envName string, ref core.TaskRef) (*core.TickResult, error) {
	facts, err := eng.ReadFacts(ctx, envName, ref, nil)
	if err != nil {
		return nil, err
	}
	var res *core.TickResult
	for _, ev := range core.ProbeEvents(eng.Workflow(), envName, core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}, facts.Task.Stage, "0") {
		if res, err = eng.Tick(ctx, ev, nil, core.ProcessOpts{DryRun: true}); err != nil {
			return nil, err
		}
		if len(res.Effects) > 0 {
			break
		}
	}
	return res, nil
}
