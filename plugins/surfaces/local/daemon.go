package local

import (
	"context"
	"errors"
	"fmt"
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

// Start runs the poll + reconcile loop until ctx ends, SIGINT/SIGTERM/SIGHUP arrives or Stop is called.
// Without opts.Foreground it starts that loop in a detached `start --foreground` process instead
// and returns once the process holds the state lock; a running daemon makes Start a no-op.
func (s *Surface) Start(ctx context.Context, def core.Definition, opts core.StartOpts) error {
	cw, err := s.validate(def)
	if err != nil {
		return err
	}
	interval, reconcileInterval, err := parseIntervals(s.name, s.cfg)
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

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	active.Store(sd.Root(), cancel)
	defer active.Delete(sd.Root())

	s.logf("started %s (surface=%s poll=%s reconcile=%s) — press Esc or Ctrl-C to stop", def.Factory.Name, s.name, interval, reconcileInterval)
	d.recoverStale(ctx)
	l := &loop{
		d:                 d,
		pollInterval:      interval,
		reconcileInterval: reconcileInterval,
		inflight:          map[string]bool{},
		queued:            map[string][]*core.Delivery{},
		since:             map[string]time.Time{},
		lastReconcile:     map[string]time.Time{},
		backoff:           map[string]taskBackoff{},
	}
	l.startSources(ctx)
	l.pass(ctx, true)
	t := time.NewTicker(interval)
	defer t.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-t.C:
			l.pass(ctx, false)
		}
	}
	s.logf("stopping %s...", def.Factory.Name)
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
