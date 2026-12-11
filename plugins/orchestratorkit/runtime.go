// Package orchestratorkit is the orchestrator runtime that hosting surfaces embed: the driver, the
// poll and reconcile loop, the delivery guarantee over a durable journal, run recovery, task
// workspaces and one-shot task runs. A surface decides where the state directory lives, which
// executor type is the default, and how the loop is hosted (a detached process, a pod).
package orchestratorkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

const defaultPollInterval = 30 * time.Second

// Config is the runtime keys of a hosting surface's surfaces.<name> block.
type Config struct {
	core.SurfaceConfig `yaml:"-"`
	Executor           string         `yaml:"executor,omitempty"`
	Harness            string         `yaml:"harness,omitempty"`
	MaxParallel        int            `yaml:"max_parallel,omitempty"`
	PollInterval       string         `yaml:"poll_interval,omitempty"`
	ReconcileInterval  string         `yaml:"reconcile_interval,omitempty"`
	WorktreeRoot       string         `yaml:"worktree_root,omitempty"`
	Extra              map[string]any `yaml:"extra,omitempty"`
}

// Options is what a hosting surface chooses when it builds a Runtime.
type Options struct {
	Name     string // surface name, as in factory.yaml
	Config   Config
	Registry *core.Registry
	// StateDir resolves the state directory of the factory called factory.
	StateDir func(factory string) (*statekit.StateDir, error)
	// DefaultExecutorType is the executor type used when Config.Executor is empty.
	DefaultExecutorType string
	// Logf receives the loop's log lines; it defaults to slog.Info.
	Logf func(format string, args ...any)
}

// Runtime is the orchestrator runtime of one surface. A hosting surface embeds it so that Submit,
// RunTask, Place, Halt and the other core surface methods promote.
type Runtime struct {
	name        string
	cfg         Config
	reg         *core.Registry
	stateDirFn  func(factory string) (*statekit.StateDir, error)
	defaultExec string
	logf        func(format string, args ...any)
}

var (
	_ core.JournalSurface = (*Runtime)(nil)
	_ core.HaltSurface    = (*Runtime)(nil)
)

// New builds a Runtime bound to the registry that supplies trackers, VCS, executors and agents.
func New(o Options) (*Runtime, error) {
	if o.Registry == nil {
		return nil, errors.New("orchestrator runtime needs a registry")
	}
	if o.StateDir == nil || o.DefaultExecutorType == "" {
		return nil, fmt.Errorf("surface %q: orchestrator runtime needs a state directory resolver and a default executor type", o.Name)
	}
	if _, _, err := parseIntervals(o.Name, o.Config); err != nil {
		return nil, err
	}
	logf := o.Logf
	if logf == nil {
		logf = func(format string, args ...any) { slog.Info(fmt.Sprintf(format, args...)) }
	}
	return &Runtime{name: o.Name, cfg: o.Config, reg: o.Registry, stateDirFn: o.StateDir, defaultExec: o.DefaultExecutorType, logf: logf}, nil
}

// parseIntervals validates and resolves poll_interval and reconcile_interval.
func parseIntervals(name string, cfg Config) (poll, reconcile time.Duration, err error) {
	poll = defaultPollInterval
	if cfg.PollInterval != "" {
		if poll, err = time.ParseDuration(cfg.PollInterval); err != nil || poll <= 0 {
			return 0, 0, fmt.Errorf("surface %q: invalid poll_interval %q", name, cfg.PollInterval)
		}
	}
	reconcile = poll
	if cfg.ReconcileInterval != "" {
		if reconcile, err = time.ParseDuration(cfg.ReconcileInterval); err != nil || reconcile <= 0 {
			return 0, 0, fmt.Errorf("surface %q: invalid reconcile_interval %q", name, cfg.ReconcileInterval)
		}
	}
	return poll, reconcile, nil
}

func (s *Runtime) ExecutorName() string        { return s.cfg.Executor }
func (s *Runtime) DefaultExecutorType() string { return s.defaultExec }

// Validate compiles def and runs every load-time check; it returns all problems at once.
func (s *Runtime) Validate(def core.Definition) (*core.CompiledWorkflow, error) {
	cw, err := core.Compile(def, s.reg)
	if err != nil {
		return nil, err
	}
	errs := core.ValidateAgainstRegistry(cw, s.reg, s.name)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return cw, nil
}

// Halt activates the kill switch in the factory's state directory.
func (s *Runtime) Halt(_ context.Context, def core.Definition, state core.HaltState) (core.HaltState, error) {
	sd, err := s.StateDir(def)
	if err != nil {
		return core.HaltState{}, err
	}
	if err := sd.WriteHalt(state); err != nil {
		return core.HaltState{}, err
	}
	return sd.ReadHalt()
}

// Resume clears the kill switch in the factory's state directory.
func (s *Runtime) Resume(_ context.Context, def core.Definition) error {
	sd, err := s.StateDir(def)
	if err != nil {
		return err
	}
	return sd.ClearHalt()
}

// ReadHalt returns the current kill-switch state from the factory's state directory.
func (s *Runtime) ReadHalt(_ context.Context, def core.Definition) (core.HaltState, error) {
	sd, err := s.StateDir(def)
	if err != nil {
		return core.HaltState{}, err
	}
	return sd.ReadHalt()
}

// StateDir returns the state directory of def's factory, as the surface chose to resolve it.
func (s *Runtime) StateDir(def core.Definition) (*statekit.StateDir, error) {
	return s.stateDirFn(def.Factory.Name)
}

// ownerID identifies who may use the state directory via statekit.OwnerID.
func ownerID(def core.Definition) string {
	return statekit.OwnerID(def.Dir)
}

// CleanExecutor tears down every run the executor still knows about (containers, sandboxes).
func (s *Runtime) CleanExecutor(ctx context.Context, def core.Definition) error {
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
func (s *Runtime) newExecutor(def core.Definition) (runtimekit.Executor, string, error) {
	name := s.cfg.Executor
	cfg := runtimekit.ExecutorConfig{Type: s.defaultExec}
	if name != "" {
		c, ok := runtimekit.Config(def).Executors[name]
		if !ok {
			return nil, "", fmt.Errorf("surface %q: unknown executor %q", s.name, name)
		}
		cfg = c
	} else {
		name = s.defaultExec
	}
	ex, err := runtimekit.NewExecutor(s.reg, def.Factory.Name, cfg)
	return ex, name, err
}

// LoopStatus reports the owner, the PID that holds the state lock and the active runs in the journal.
func (s *Runtime) LoopStatus(ctx context.Context, def core.Definition) (core.SurfaceStatus, error) {
	st := core.SurfaceStatus{Surface: s.name}
	sd, err := s.StateDir(def)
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
	j, err := s.OpenJournal(sd)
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
func (s *Runtime) RunTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts core.RunOpts) (*core.TickResult, error) {
	cw, err := s.Validate(def)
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
	sd, err := s.StateDir(def)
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
func (s *Runtime) Submit(ctx context.Context, def core.Definition, d core.Delivery) (core.SubmitResult, error) {
	cw, err := s.Validate(def)
	if err != nil {
		return core.SubmitResult{}, err
	}
	sd, err := s.StateDir(def)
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
