package orchestratorkit

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
// same state directory fails. With opts.Update it changes over to a newer version of the definition
// while it runs; see upgrade.
func (s *Runtime) Serve(ctx context.Context, def core.Definition, opts core.StartOpts) error {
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
	touchHeartbeat(sd.File(HeartbeatFile))

	j, err := s.OpenJournal(sd)
	if err != nil {
		return err
	}
	defer j.Close()
	d, err := s.newDriverOn(ctx, def, cw, sd, j, core.NewDeliveries(j))
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	active.Store(sd.Root(), cancel)
	defer active.Delete(sd.Root())

	s.logf("started %s (surface=%s poll=%s reconcile=%s%s) — press Esc or Ctrl-C to stop", def.Factory.Name, s.name, interval, reconcileInterval, versionTag(def))
	d.recoverStale(ctx, nil)
	u := &upgrade{update: opts.Update, sd: sd, done: make(chan candidate, 1), loop: newLoop(d, interval, reconcileInterval)}
	u.record(nil)
	u.loop.startSources(ctx)
	u.loop.pass(ctx, true)
	touchHeartbeat(sd.File(HeartbeatFile))
	t := time.NewTimer(interval)
	defer t.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case c := <-u.done:
			u.finish(ctx, c)
		case <-t.C:
			touchHeartbeat(sd.File(HeartbeatFile))
			u.loop.pass(ctx, false)
			u.look(ctx)
			touchHeartbeat(sd.File(HeartbeatFile))
			t.Reset(u.loop.pollInterval)
		}
	}
	s.logf("stopping %s...", def.Factory.Name)
	u.close(ctx)
	return nil
}

// HeartbeatFile is the file in the state directory that Serve touches at the start and end of every
// pass, so a hosting surface can tell a wedged loop from a live one by its age.
const HeartbeatFile = "heartbeat"

func touchHeartbeat(path string) {
	now := time.Now()
	if err := os.Chtimes(path, now, now); errors.Is(err, fs.ErrNotExist) {
		_ = os.WriteFile(path, nil, 0o644)
	}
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
