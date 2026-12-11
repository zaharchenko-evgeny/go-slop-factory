package orchestratorkit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// active maps a state directory to the cancel func of the Serve loop running in this process,
// so StopLoop can end it without signalling (and killing) its own process.
var active sync.Map

// Serve runs the poll + reconcile loop in this process until ctx ends, SIGINT/SIGTERM/SIGHUP arrives
// or StopLoop is called. It holds the state lock for the whole loop, so a second Serve on the
// same state directory fails.
func (s *Runtime) Serve(ctx context.Context, def core.Definition) error {
	cw, err := s.Validate(def)
	if err != nil {
		return err
	}
	interval, reconcileInterval, err := parseIntervals(s.name, s.cfg)
	if err != nil {
		return err
	}
	sd, err := s.StateDir(def)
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

// StopLoop asks the factory that holds the state lock to exit: SIGTERM, or SIGKILL when now is set.
// A loop running in this process is cancelled instead of signalled.
func (s *Runtime) StopLoop(_ context.Context, def core.Definition, now bool) error {
	sd, err := s.StateDir(def)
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
