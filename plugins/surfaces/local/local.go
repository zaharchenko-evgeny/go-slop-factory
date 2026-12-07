// Package local is the surface that runs the factory on this machine: a daemon (Start) that
// polls trackers and reconciles tasks, plus a one-shot driver (RunTask). State lives outside the
// checkout in <state>/<factory>/ (owner marker, flock, SQLite journal, run dirs, worktrees).
package local

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/runtime"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/workspace"
)

// Type is the surface type name in factory.yaml.
const Type = "local"

const defaultPollInterval = 30 * time.Second

type plugin struct{}

// Plugin registers the "local" surface.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "surface-local" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterSurface(Type, func(name string, cfg core.SurfaceConfig, reg *core.Registry) (core.Surface, error) {
		return New(name, cfg, reg)
	})
	return nil
}

// Surface implements core.Surface on the local machine.
type Surface struct {
	name string
	cfg  core.SurfaceConfig
	reg  *core.Registry
	logf func(format string, args ...any)
}

var _ core.Surface = (*Surface)(nil)

// New builds a local surface bound to the registry that supplies trackers, VCS, executors and agents.
func New(name string, cfg core.SurfaceConfig, reg *core.Registry) (*Surface, error) {
	if reg == nil {
		return nil, errors.New("local surface needs a registry")
	}
	return &Surface{name: name, cfg: cfg, reg: reg, logf: log.Printf}, nil
}

func (s *Surface) Name() string { return s.name }

// SupportedEffects lists every standard effect kind: the local surface applies them all.
func (s *Surface) SupportedEffects() []string {
	return []string{
		core.EffectStageSet, core.EffectLabelSet, core.EffectLabelUnset, core.EffectFieldSet,
		core.EffectCommentPut, core.EffectCommentUpsert, core.EffectAssign, core.EffectIssueCreate,
		core.EffectLessonRecord, core.EffectBlockerPark, core.EffectPROpen, core.EffectReviewPut,
		core.EffectPRRequestReviewers, core.EffectPRMirrorStage, core.EffectBranchUpdate, core.EffectMerge,
		core.EffectRunStart, core.EffectRunCancel, core.EffectNotify, core.EffectLogPut,
	}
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
	cw, err := core.Compile(def)
	if err != nil {
		return nil, err
	}
	errs := core.ValidateAgainstRegistry(cw, s.reg, s.name)
	errs = append(errs, runtime.CheckPromptBudgets(def)...)
	errs = append(errs, runtime.VerifySkillChecksums(def)...)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return cw, nil
}

func (s *Surface) stateDir(def core.Definition) (*state.StateDir, error) {
	return state.NewStateDir(def.Factory.Name)
}

// ownerID identifies who may use the state directory: the git remote of the definition
// (stable across checkouts), else the definition directory.
func ownerID(def core.Definition) string {
	cmd := exec.Command("git", "-C", def.Dir, "remote", "get-url", "origin")
	if out, err := cmd.Output(); err == nil {
		if u := strings.TrimSpace(string(out)); u != "" {
			return u
		}
	}
	return def.Dir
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
	if fileExists(sd.JournalPath()) {
		add("noop", "journal", sd.JournalPath(), "")
	} else {
		add("create", "journal", sd.JournalPath(), "")
	}
	eng, err := core.NewEngine(cw, s.reg)
	if err != nil {
		return core.Plan{}, err
	}
	trackers := make([]string, 0, len(eng.Trackers))
	for n := range eng.Trackers {
		trackers = append(trackers, n)
	}
	sort.Strings(trackers)
	for _, n := range trackers {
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
	j, err := state.OpenJournal(sd.JournalPath())
	if err != nil {
		return err
	}
	if err := j.Close(); err != nil {
		return err
	}
	eng, err := core.NewEngine(cw, s.reg)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(eng.Trackers))
	for n := range eng.Trackers {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := eng.Trackers[n].EnsureStages(ctx, stageNames(cw)); err != nil {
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
	if fileExists(sd.JournalPath()) {
		if j, err := state.OpenJournal(sd.JournalPath()); err == nil {
			if runs, err := j.ListActiveRuns(ctx); err == nil {
				for _, r := range runs {
					_ = j.FinishRun(ctx, r.RunID, core.RunStateLost, "", "factory removed")
				}
			}
			j.Close()
		}
	}
	errs = append(errs, s.cleanExecutor(ctx, def))
	root := filepath.Join(sd.WorktreeRoot(s.cfg.WorktreeRoot), def.Factory.Name)
	wm := workspace.New(sd, s.cfg.WorktreeRoot)
	if entries, err := os.ReadDir(root); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				errs = append(errs, wm.Teardown(ctx, core.Workspace{RootDir: filepath.Join(root, e.Name())}))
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

func waitUnlocked(ctx context.Context, sd *state.StateDir, d time.Duration) bool {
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

// active maps a state directory to the cancel func of the Start loop running in this process,
// so Stop can end it without signalling (and killing) its own process.
var active sync.Map

// Start runs the poll + reconcile loop until ctx ends, SIGINT/SIGTERM arrives or Stop is called.
func (s *Surface) Start(ctx context.Context, def core.Definition, opts core.StartOpts) error {
	cw, err := s.validate(def)
	if err != nil {
		return err
	}
	interval := defaultPollInterval
	if s.cfg.PollInterval != "" {
		if interval, err = time.ParseDuration(s.cfg.PollInterval); err != nil || interval <= 0 {
			return fmt.Errorf("surface %q: invalid poll_interval %q", s.name, s.cfg.PollInterval)
		}
	}
	sd, err := s.stateDir(def)
	if err != nil {
		return err
	}
	if err := sd.Init(ownerID(def)); err != nil {
		return err
	}
	lock, err := sd.AcquireLock()
	if err != nil {
		return err
	}
	defer lock.Release()

	d, err := s.newDriver(def, cw, sd)
	if err != nil {
		return err
	}
	defer d.close()

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	active.Store(sd.Root(), cancel)
	defer active.Delete(sd.Root())

	d.recoverStale(ctx)
	l := &loop{d: d, sem: make(chan struct{}, max(1, s.cfg.MaxParallel)), inflight: map[string]bool{}, since: map[string]time.Time{}}
	l.pass(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-t.C:
			l.pass(ctx)
		}
	}
	l.wg.Wait()
	return nil
}

// loop is the daemon's poll + reconcile state.
type loop struct {
	d   *driver
	sem chan struct{}
	wg  sync.WaitGroup

	mu       sync.Mutex
	inflight map[string]bool
	since    map[string]time.Time // per environment: last successful poll
}

// pass polls every environment's tracker for wake events, then reconciles all active tasks.
func (l *loop) pass(ctx context.Context) {
	d := l.d
	envs := make([]string, 0, len(d.def.Factory.Environments))
	for n := range d.def.Factory.Environments {
		envs = append(envs, n)
	}
	sort.Strings(envs)
	for _, envName := range envs {
		env := d.def.Factory.Environments[envName]
		tr, ok := d.eng.Trackers[env.Tracker]
		if !ok || ctx.Err() != nil {
			continue
		}
		began := time.Now().UTC()
		l.mu.Lock()
		since := l.since[envName]
		l.mu.Unlock()
		events, err := tr.Poll(ctx, env.Scope, since)
		if err != nil {
			d.s.logf("poll %s/%s: %v", envName, env.Tracker, err)
		} else {
			l.mu.Lock()
			l.since[envName] = began
			l.mu.Unlock()
			for _, ev := range events {
				ev.Environment = envName
				if fresh, err := d.j.AcceptEvent(ctx, ev); err != nil {
					d.s.logf("inbox: %v", err)
				} else if fresh {
					ev := ev
					l.spawn(ctx, envName, ev.Task, &ev)
				}
			}
		}
		refs, err := tr.ListActive(ctx, env.Scope)
		if err != nil {
			d.s.logf("list active %s/%s: %v", envName, env.Tracker, err)
			continue
		}
		for _, ref := range refs {
			l.spawn(ctx, envName, ref, nil)
		}
	}
}

// spawn drives one task in the background unless it is already being driven or every slot is busy.
func (l *loop) spawn(ctx context.Context, envName string, ref core.TaskRef, first *core.Event) {
	key := envName + "|" + ref.String()
	l.mu.Lock()
	if l.inflight[key] {
		l.mu.Unlock()
		return
	}
	select {
	case l.sem <- struct{}{}:
	default:
		l.mu.Unlock()
		return // busy: the next pass retries
	}
	l.inflight[key] = true
	l.mu.Unlock()
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		defer func() {
			l.mu.Lock()
			delete(l.inflight, key)
			l.mu.Unlock()
			<-l.sem
		}()
		if _, err := l.d.drive(ctx, envName, ref, false, first); err != nil && ctx.Err() == nil {
			l.d.s.logf("drive %s: %v", ref, err)
		}
	}()
}

// Stop asks the running factory to exit: SIGTERM, or SIGKILL when now is set.
func (s *Surface) Stop(ctx context.Context, def core.Definition, now bool) error {
	sd, err := s.stateDir(def)
	if err != nil {
		return err
	}
	pid, ok := sd.ReadLockPID()
	if !ok {
		return nil
	}
	if pid == os.Getpid() {
		if c, ok := active.Load(sd.Root()); ok {
			c.(context.CancelFunc)()
			return nil
		}
	}
	sig := syscall.SIGTERM
	if now {
		sig = syscall.SIGKILL
	}
	if err := syscall.Kill(pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("signal pid %d: %w", pid, err)
	}
	return nil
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
	if fileExists(sd.JournalPath()) {
		j, err := state.OpenJournal(sd.JournalPath())
		if err != nil {
			return st, err
		}
		defer j.Close()
		runs, err := j.ListActiveRuns(ctx)
		if err != nil {
			return st, err
		}
		st.ActiveRuns = len(runs)
	}
	return st, nil
}

// RunTask drives one task through the core loop. DryRun decides one tick and applies nothing.
func (s *Surface) RunTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts core.RunOpts) (*core.TickResult, error) {
	cw, err := s.validate(def)
	if err != nil {
		return nil, err
	}
	if opts.DryRun {
		eng, err := core.NewEngine(cw, s.reg)
		if err != nil {
			return nil, err
		}
		envName, ref, err := resolveEnv(ctx, eng, def, ref, opts)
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
	d, err := s.newDriver(def, cw, sd)
	if err != nil {
		return nil, err
	}
	defer d.close()
	envName, ref, err := resolveEnv(ctx, d.eng, def, ref, opts)
	if err != nil {
		return nil, err
	}
	return d.drive(ctx, envName, ref, opts.Step, nil)
}

// resolveEnv picks the environment of a task: the requested one, else the first environment
// on the task's tracker whose scope matches the task's fields.
func resolveEnv(ctx context.Context, eng *core.Engine, def core.Definition, ref core.TaskRef, opts core.RunOpts) (string, core.TaskRef, error) {
	envs := def.Factory.Environments
	if opts.Environment != "" {
		env, ok := envs[opts.Environment]
		if !ok {
			return "", ref, fmt.Errorf("unknown environment %q", opts.Environment)
		}
		if ref.Tracker == "" {
			ref.Tracker = env.Tracker
		}
		return opts.Environment, ref, nil
	}
	names := make([]string, 0, len(envs))
	for n, e := range envs {
		if ref.Tracker == "" || e.Tracker == ref.Tracker {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "", ref, fmt.Errorf("no environment uses tracker %q", ref.Tracker)
	}
	for _, n := range names {
		env := envs[n]
		tr, ok := eng.Trackers[env.Tracker]
		if !ok {
			continue
		}
		tf, err := tr.ReadTask(ctx, core.TaskRef{Tracker: env.Tracker, ID: ref.ID})
		if err != nil {
			return "", ref, err
		}
		match := true
		for k, v := range env.Scope {
			match = match && tf.Fields[k] == v
		}
		if match {
			ref.Tracker = env.Tracker
			return n, ref, nil
		}
	}
	return "", ref, fmt.Errorf("task %s matches the scope of none of the environments %v", ref, names)
}

// probeEvents are tried in order: a stage change, then the reconcile tick.
func probeEvents(envName string, ref core.TaskRef, stage string, n int) []core.Event {
	return []core.Event{
		{Key: core.EffectKey("probe", "stage", envName, ref.String(), stage, fmt.Sprint(n)), Kind: core.EventStageChanged,
			Environment: envName, Task: ref, Data: map[string]any{"stage": stage}},
		{Key: core.EffectKey("probe", "tick", envName, ref.String(), stage, fmt.Sprint(n)), Kind: core.EventScheduleTick,
			Environment: envName, Task: ref},
	}
}

// dryTick decides the first probe event that yields effects, applying none.
func dryTick(ctx context.Context, eng *core.Engine, envName string, ref core.TaskRef) (*core.TickResult, error) {
	facts, err := eng.ReadFacts(ctx, envName, ref, nil)
	if err != nil {
		return nil, err
	}
	var res *core.TickResult
	for _, ev := range probeEvents(envName, core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}, facts.Task.Stage, 0) {
		if res, err = eng.Tick(ctx, ev, nil, true); err != nil {
			return nil, err
		}
		if len(res.Effects) > 0 {
			break
		}
	}
	return res, nil
}
