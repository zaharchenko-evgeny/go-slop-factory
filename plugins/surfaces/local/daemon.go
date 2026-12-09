package local

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// active maps a state directory to the cancel func of the Start loop running in this process,
// so Stop can end it without signalling (and killing) its own process.
var active sync.Map

// executablePath resolves the binary re-run as the background daemon.
var executablePath = os.Executable

// daemonStartTimeout bounds how long Start waits for the background daemon to take the lock.
const daemonStartTimeout = 5 * time.Second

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

// startDaemon spawns `<exe> -C <dir> --surface <name> start --foreground` in its own session,
// logging to <state>/logs/daemon.log, and waits until it holds the state lock.
func (s *Surface) startDaemon(ctx context.Context, def core.Definition, sd *statekit.StateDir) error {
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
			if err := src.Run(ctx, func(ev core.Event) error { return l.emit(ctx, ev) }); err != nil && ctx.Err() == nil {
				s.logf("event source %s: %v", name, err)
			}
		}()
	}
}

// emit accepts one event from an EventSource as a durable delivery and dispatches it. It returns the
// Accept error when the event was not stored; a duplicate is not an error.
func (l *loop) emit(ctx context.Context, ev core.Event) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	dl := core.Delivery{Event: ev}
	fresh, err := l.d.dl.Accept(ctx, dl)
	if err != nil {
		return fmt.Errorf("accept event %s: %w", ev.Key, err)
	}
	if fresh {
		l.dispatch(ctx, dl)
	}
	return nil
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
		tr, ok := d.eng.Tracker(env.Tracker)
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
		if !errors.Is(err, statekit.ErrTaskLocked) {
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
			if dl != nil && !l.d.stillPending(ctx, dl.Event.Key) {
				l.d.dl.Release(dl.Event.Key)
				dl = nil
			}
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
