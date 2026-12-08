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
	"maps"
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
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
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

var _ core.ExecutorSurface = (*Surface)(nil)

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

func (s *Surface) OpenRunStats(ctx context.Context, cw *core.CompiledWorkflow, journal core.Journal) (core.RunStatsProvider, io.Closer, error) {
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
	stats, err := s.reg.NewRunStats(s.cfg.RunStats, core.RunStatsConfig{Path: sd.JournalPath(), Extra: s.cfg.Extra})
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
	errs = append(errs, runtime.CheckPromptBudgets(def)...)
	errs = append(errs, runtime.VerifySkillChecksums(def)...)
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return cw, nil
}

// defaultJournal is the journal plugin used when the surface config does not name one.
const defaultJournal = "sqlite"

// openJournal opens the journal plugin the surface is configured with. The delivery guarantee
// needs a durable journal, so any other journal is refused.
func (s *Surface) openJournal(sd *state.StateDir) (core.Journal, error) {
	kind := s.cfg.Journal
	if kind == "" {
		kind = defaultJournal
	}
	j, err := s.reg.NewJournal(kind, core.JournalConfig{Path: sd.JournalPath(), Extra: s.cfg.Extra})
	if err != nil || j.Durable() {
		return j, err
	}
	_ = j.Close()
	return nil, fmt.Errorf("surface %q: journal %q stores nothing across restarts, so the local surface cannot keep its delivery guarantee; use journal %q", s.name, kind, defaultJournal)
}

func (s *Surface) stateDir(def core.Definition) (*state.StateDir, error) {
	return state.NewStateDir(def.Factory.Name)
}

// ownerID identifies who may use the state directory via state.OwnerID.
func ownerID(def core.Definition) string {
	return state.OwnerID(def.Dir)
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
	eng, err := core.NewEngine(cw, s.reg, core.EngineOptions{})
	if err != nil {
		return core.Plan{}, err
	}
	defer eng.Close()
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

// executablePath resolves the binary re-run as the background daemon.
var executablePath = os.Executable

// daemonStartTimeout bounds how long Start waits for the background daemon to take the lock.
const daemonStartTimeout = 5 * time.Second

// Start runs the poll + reconcile loop until ctx ends, SIGINT/SIGTERM arrives or Stop is called.
// Without opts.Foreground it starts that loop in a detached `start --foreground` process instead
// and returns once the process holds the state lock; a running daemon makes Start a no-op.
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
	if !opts.Foreground {
		return s.startDaemon(ctx, def, sd)
	}
	lock, err := sd.AcquireLock()
	if err != nil {
		return err
	}
	defer lock.Release()

	d, err := s.newDriver(ctx, def, cw, sd)
	if err != nil {
		return err
	}
	defer d.close(ctx)

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	active.Store(sd.Root(), cancel)
	defer active.Delete(sd.Root())

	d.recoverStale(ctx)
	l := &loop{d: d, inflight: map[string]bool{}, queued: map[string][]*core.Delivery{}, since: map[string]time.Time{}}
	l.startSources(ctx)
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

// startDaemon spawns `<exe> -C <dir> --surface <name> start --foreground` in its own session,
// logging to <state>/logs/daemon.log, and waits until it holds the state lock.
func (s *Surface) startDaemon(ctx context.Context, def core.Definition, sd *state.StateDir) error {
	if _, running := sd.ReadLockPID(); running {
		return nil
	}
	exe, err := executablePath()
	if err != nil {
		return fmt.Errorf("resolve factory executable: %w", err)
	}
	logPath := filepath.Join(sd.LogsDir(), "daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	cmd := exec.Command(exe, "-C", def.Dir, "--surface", s.name, "start", "--foreground")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }() // reaps the child whenever it exits
	deadline := time.NewTimer(daemonStartTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, running := sd.ReadLockPID(); running {
			return nil
		}
		select {
		case err := <-exited:
			if _, running := sd.ReadLockPID(); running {
				return nil // another daemon won the lock race
			}
			return fmt.Errorf("daemon exited before taking the lock (%v); %s:\n%s", err, logPath, logTail(logPath))
		case <-deadline.C:
			return fmt.Errorf("daemon pid %d did not take the lock within %s; %s:\n%s", cmd.Process.Pid, daemonStartTimeout, logPath, logTail(logPath))
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// logTail returns the last 20 lines of the file at path.
func logTail(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return strings.Join(lines, "\n")
}

// loop is the daemon's poll + reconcile state.
type loop struct {
	d  *driver
	wg sync.WaitGroup

	mu       sync.Mutex
	inflight map[string]bool
	queued   map[string][]*core.Delivery // deliveries that arrived while their task was being driven
	since    map[string]time.Time        // per environment: start of the last poll whose events were all accepted
}

// startSources runs every registered EventSource in its own goroutine until ctx ends. A source that
// fails to build or run is logged and does not stop the others.
func (l *loop) startSources(ctx context.Context) {
	s := l.d.s
	for _, name := range core.ListEventSources(s.reg) {
		fn, ok := core.LookupEventSource(s.reg, name)
		if !ok {
			continue
		}
		cfg := map[string]any{} // each source gets its own copy
		maps.Copy(cfg, s.cfg.Extra)
		src, err := fn(l.d.def, cfg)
		if err != nil {
			s.logf("event source %s: %v", name, err)
			continue
		}
		if src == nil {
			continue
		}
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			if err := src.Run(ctx, func(ev core.Event) { l.emit(ctx, ev) }); err != nil && ctx.Err() == nil {
				s.logf("event source %s: %v", name, err)
			}
		}()
	}
}

// emit accepts one event from an EventSource as a durable delivery and dispatches it.
func (l *loop) emit(ctx context.Context, ev core.Event) {
	if ctx.Err() != nil {
		return
	}
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	dl := core.Delivery{Event: ev}
	if fresh, err := l.d.dl.Accept(ctx, dl); err != nil {
		l.d.s.logf("accept event %s: %v", ev.Key, err)
		return
	} else if !fresh {
		return
	}
	l.dispatch(ctx, dl)
}

// recover dispatches the pending deliveries nobody in this process holds: those left by a crash,
// by a failed attempt, or by a drive that ended before it processed them.
func (l *loop) recover(ctx context.Context) {
	pending, err := l.d.dl.Recover(ctx)
	if err != nil {
		l.d.s.logf("recover pending events: %v", err)
		return
	}
	for _, dl := range pending {
		ready, err := l.d.completionReady(ctx, dl)
		if err != nil {
			l.d.s.logf("check delivery %s: %v", dl.Event.Key, err)
		}
		if err != nil || !ready {
			l.d.dl.Release(dl.Event.Key)
			continue
		}
		l.dispatch(ctx, dl)
	}
}

// dispatch processes one claimed delivery and settles it once its drives end: a task event drives
// its task, as does a taskless event whose branch is an active task's PR branch; any other
// taskless event runs the rules that match without a task, and a generic (node-less) schedule tick
// also reconciles every task.
func (l *loop) dispatch(ctx context.Context, dl core.Delivery) {
	d := l.d
	ev := dl.Event
	if err := d.checkHalt(ctx, ""); err != nil {
		d.dl.Release(ev.Key)
		return
	}
	if ev.Task.ID != "" {
		envName, _, tracker, err := d.eng.ResolveEnvironment(ctx, ev.Environment, ev.Task.Tracker, ev.Task.ID)
		if err != nil {
			d.s.logf("event %s: %v", ev.Key, err)
			d.settle(ctx, ev.Key, err)
			return
		}
		dl.Event.Environment, dl.Event.Task.Tracker = envName, tracker
		l.spawn(ctx, envName, dl.Event.Task, &dl)
		return
	}
	envs := []string{ev.Environment}
	if ev.Environment == "" {
		envs = d.envNames()
	}
	if branch, _ := ev.Data["branch"].(string); branch != "" {
		if envName, ref, ok := d.taskForBranch(ctx, envs, branch); ok {
			dl.Event.Task, dl.Event.Environment = ref, envName
			l.spawn(ctx, envName, ref, &dl)
			return
		}
	}
	var (
		mu      sync.Mutex
		errs    []error
		running sync.WaitGroup
	)
	for _, envName := range envs {
		l.wg.Add(1)
		running.Add(1)
		go func() {
			defer l.wg.Done()
			defer running.Done()
			err := d.driveTaskless(ctx, envName, dl)
			if err != nil && ctx.Err() == nil {
				d.s.logf("event %s in %s: %v", ev.Key, envName, err)
			}
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}()
	}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		running.Wait()
		d.settle(ctx, ev.Key, errors.Join(errs...))
	}()
	if node, _ := ev.Data["node"].(string); ev.Kind == core.EventScheduleTick && node == "" {
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			l.pass(ctx)
		}()
	}
}

// pass re-dispatches pending deliveries, polls every environment's tracker for wake events, then
// reconciles all active tasks.
func (l *loop) pass(ctx context.Context) {
	d := l.d
	if err := d.checkHalt(ctx, ""); err != nil {
		return
	}
	if err := d.recoverCompletions(ctx, nil); err != nil {
		d.s.logf("recover completions: %v", err)
	}
	d.recoverStale(ctx)
	l.recover(ctx)
	runs, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		d.s.logf("list active runs for recovery: %v", err)
	}
	for _, r := range runs {
		if r.Recovery != nil && r.TaskID != "" {
			if _, ok := d.def.Factory.Environments[r.Environment]; ok {
				l.spawn(ctx, r.Environment, core.TaskRef{Tracker: r.Tracker, ID: r.TaskID}, nil)
			}
		}
	}
	for _, envName := range d.envNames() {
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
			accepted := true
			for _, ev := range events {
				ev.Environment = envName
				dl := core.Delivery{Event: ev}
				if fresh, err := d.dl.Accept(ctx, dl); err != nil {
					d.s.logf("accept event %s: %v", ev.Key, err)
					accepted = false
				} else if fresh {
					l.spawn(ctx, envName, ev.Task, &dl)
				}
			}
			if accepted { // else the next poll returns the events again; Accept drops the duplicates
				l.mu.Lock()
				l.since[envName] = began
				l.mu.Unlock()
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

// envNames lists the factory's environments in name order.
func (d *driver) envNames() []string {
	envs := make([]string, 0, len(d.def.Factory.Environments))
	for n := range d.def.Factory.Environments {
		envs = append(envs, n)
	}
	sort.Strings(envs)
	return envs
}

// taskForBranch finds the active task in envs whose PR branch is branch.
func (d *driver) taskForBranch(ctx context.Context, envs []string, branch string) (string, core.TaskRef, bool) {
	for _, envName := range envs {
		env := d.def.Factory.Environments[envName]
		tr, ok := d.eng.Trackers[env.Tracker]
		if !ok {
			continue
		}
		refs, err := tr.ListActive(ctx, env.Scope)
		if err != nil {
			d.s.logf("list active %s/%s: %v", envName, env.Tracker, err)
			continue
		}
		for _, ref := range refs {
			if tf, err := tr.ReadTask(ctx, ref); err == nil && core.CanonicalBranch(d.eng.Workflow.Definition, envName, tf) == branch {
				return envName, ref, true
			}
		}
	}
	return "", core.TaskRef{}, false
}

// spawn drives one task in the background unless it is leased, locked by another process or
// already being driven; a delivery for a task being driven is queued and drives it again once the
// current drive ends. Each delivery is settled when its drive ends; one for a leased or locked task
// stays pending for a later pass.
// Concurrency across agent executions is bounded per-run by driver.sem.
func (l *loop) spawn(ctx context.Context, envName string, ref core.TaskRef, first *core.Delivery) {
	if l.d.sd.IsTaskLeased(ref.Tracker, ref.ID) {
		if first != nil {
			l.d.dl.Release(first.Event.Key)
		}
		return
	}
	key := envName + "|" + ref.String()
	l.mu.Lock()
	if l.inflight[key] {
		if first != nil {
			l.queued[key] = append(l.queued[key], first)
		}
		l.mu.Unlock()
		return
	}
	l.inflight[key] = true
	l.mu.Unlock()
	lock, err := l.d.sd.AcquireTaskLock(ref.Tracker, ref.ID)
	if err != nil {
		if !errors.Is(err, state.ErrTaskLocked) {
			l.d.s.logf("drive %s: %v", ref, err)
		}
		l.mu.Lock()
		for _, left := range append(l.queued[key], first) {
			if left != nil {
				l.d.dl.Release(left.Event.Key)
			}
		}
		delete(l.inflight, key)
		delete(l.queued, key)
		l.mu.Unlock()
		return
	}
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		for dl := first; ; {
			_, err := l.d.drive(ctx, envName, ref, false, dl)
			if err != nil && ctx.Err() == nil {
				l.d.s.logf("drive %s: %v", ref, err)
			}
			if dl != nil {
				l.d.settle(ctx, dl.Event.Key, err)
			}
			l.mu.Lock()
			q := l.queued[key]
			if len(q) == 0 || ctx.Err() != nil {
				lock.Release() // before inflight clears, so the next spawn of this task can take it
				for _, left := range q {
					l.d.dl.Release(left.Event.Key)
				}
				delete(l.inflight, key)
				delete(l.queued, key)
				l.mu.Unlock()
				return
			}
			dl, l.queued[key] = q[0], q[1:]
			l.mu.Unlock()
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

// drivePending drives and settles the pending deliveries of ref, such as a Submit that left run.start
// effects to launch, before the caller probes the task. The lock of ref must be held.
func (d *driver) drivePending(ctx context.Context, envName string, ref core.TaskRef, step bool) (*core.TickResult, error) {
	pending, err := d.dl.Recover(ctx)
	if err != nil {
		return nil, fmt.Errorf("recover pending events: %w", err)
	}
	var mine []core.Delivery
	for _, dl := range pending {
		if dl.Event.Task.Tracker == ref.Tracker && dl.Event.Task.ID == ref.ID {
			mine = append(mine, dl)
		} else {
			d.dl.Release(dl.Event.Key)
		}
	}
	var last *core.TickResult
	for i, dl := range mine {
		ready, err := d.recoverAcceptedCompletion(ctx, ref, dl)
		if !ready {
			d.dl.Release(dl.Event.Key)
			if err != nil {
				for _, left := range mine[i+1:] {
					d.dl.Release(left.Event.Key)
				}
				return last, err
			}
			continue
		}
		res, err := d.drive(ctx, envName, ref, step, &dl)
		d.settle(ctx, dl.Event.Key, err)
		last = cmp.Or(res, last)
		if err != nil {
			for _, left := range mine[i+1:] {
				d.dl.Release(left.Event.Key)
			}
			return last, err
		}
	}
	return last, nil
}

// Submit accepts d durably and applies it under the task lock, or for a taskless d under the state
// lock. When another driver holds that lock, d stays pending and the daemon's next pass applies it.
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
		return core.SubmitResult{}, fmt.Errorf("event %s was accepted before", ev.Key)
	}
	var lock *state.Lock
	if ev.Task.ID != "" {
		lock, err = sd.AcquireTaskLock(ev.Task.Tracker, ev.Task.ID)
	} else {
		lock, err = sd.AcquireLock()
	}
	if err != nil {
		dr.dl.Release(ev.Key)
		if errors.Is(err, state.ErrTaskLocked) || errors.Is(err, state.ErrLocked) {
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
	for _, ev := range core.ProbeEvents(eng.Workflow, envName, core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}, facts.Task.Stage, "0") {
		if res, err = eng.Tick(ctx, ev, nil, core.ProcessOpts{DryRun: true}); err != nil {
			return nil, err
		}
		if len(res.Effects) > 0 {
			break
		}
	}
	return res, nil
}
