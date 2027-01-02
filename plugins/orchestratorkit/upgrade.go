package orchestratorkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// upgrade moves a running factory to newer versions of its definition. Every version has its own loop
// and driver, on one journal. The newest one polls and starts agents. An older one is retired: it
// finishes the agents it started, by the rules they started with, and then closes.
type upgrade struct {
	update func(context.Context, core.Definition) (core.Definition, error)
	sd     *statekit.StateDir
	loop   *loop          // the newest version
	older  sync.WaitGroup // the retired ones
	busy   bool
	done   chan candidate
	state  statekit.VersionState

	refusedDir string // the version that was refused last, tried again only after retryAt
	retryAt    time.Time
}

// candidate is the answer to one look for a newer version: a driver ready to take over, or why there
// is none. Without either the running version is the wanted one.
type candidate struct {
	def     core.Definition
	d       *driver
	err     error
	skipped bool
}

// versionTag names the version of def in a log line.
func versionTag(def core.Definition) string {
	if def.Version == "" {
		return ""
	}
	return " version=" + def.Version
}

// look asks for the wanted version and prepares it in the background, one at a time.
func (u *upgrade) look(ctx context.Context) {
	cur := u.loop.d
	if cur.def.Home != "" { // PruneVersions in any process must see that the copy is in use
		now := time.Now()
		_ = os.Chtimes(cur.def.Dir, now, now)
	}
	if u.update == nil || u.busy {
		return
	}
	u.busy = true
	refused, wait := u.refusedDir, time.Now().Before(u.retryAt)
	go func() {
		c := candidate{}
		c.def, c.err = u.update(ctx, cur.def)
		switch {
		case c.err != nil || c.def.Dir == cur.def.Dir:
		case wait && c.def.Dir == refused:
			c.skipped = true
		default:
			c.d, c.err = cur.successor(ctx, c.def)
		}
		u.done <- c
	}()
}

// finish acts on the answer of look.
func (u *upgrade) finish(ctx context.Context, c candidate) {
	u.busy = false
	switch {
	case c.skipped || ctx.Err() != nil:
		if c.d != nil {
			c.d.close(ctx)
		}
	case c.err != nil:
		u.refusedDir = c.def.Dir
		u.retryAt = time.Now().Add(max(u.loop.reconcileInterval, 10*u.loop.pollInterval))
		u.record(&statekit.RefusedVersion{Version: c.def.Version, Error: c.err.Error(), At: time.Now().UTC()})
	case c.d == nil:
		u.refusedDir = ""
		if u.state.Refused != nil {
			u.record(nil)
		}
	default:
		u.refusedDir = ""
		u.take(ctx, c.d)
	}
}

// take makes d the running version. The event sources of the old one stop first: both may need the same
// port.
func (u *upgrade) take(ctx context.Context, d *driver) {
	old := u.loop
	old.d.retired.Store(true)
	old.stopSources()
	old.sources.Wait()
	poll, reconcile, _ := parseIntervals(d.s.name, d.s.cfg) // newDriverOn checked them
	u.loop = newLoop(d, poll, reconcile)
	old.mu.Lock()
	maps.Copy(u.loop.since, old.since)
	old.mu.Unlock()
	d.s.logf("definition changed: %s -> %s; running agents finish on the old version", old.d.def.Version, d.def.Version)
	u.record(nil)
	u.older.Add(1)
	go func() {
		defer u.older.Done()
		old.wg.Wait()
		old.d.close(ctx)
	}()
	u.loop.startSources(ctx)
	u.loop.pass(ctx, true)
}

// record saves which version runs and why a newer one does not, and logs a new reason once.
func (u *upgrade) record(refused *statekit.RefusedVersion) {
	def, last := u.loop.d.def, u.state
	if last.Dir != def.Dir {
		last = statekit.VersionState{Dir: def.Dir, Version: def.Version, Since: time.Now().UTC(), Refused: last.Refused}
	}
	if refused != nil && (last.Refused == nil || last.Refused.Error != refused.Error) {
		u.loop.d.s.logf("stay on version %s, cannot change to %s: %s", def.Version, cmp.Or(refused.Version, "the wanted one"), refused.Error)
	}
	last.Refused = refused
	u.state = last
	if err := u.sd.WriteVersion(last); err != nil {
		u.loop.d.s.logf("record the running version: %v", err)
	}
}

// close waits for the agents of every version. ctx has ended.
func (u *upgrade) close(ctx context.Context) {
	if u.busy {
		if c := <-u.done; c.d != nil {
			c.d.close(ctx)
		}
	}
	u.loop.stopSources()
	u.loop.sources.Wait()
	u.loop.wg.Wait()
	u.older.Wait()
	u.loop.d.close(ctx)
}

// successor builds the driver of a newer version on the journal of d, or says why it cannot take over.
func (d *driver) successor(ctx context.Context, def core.Definition) (_ *driver, err error) {
	if def.Factory.Name != d.def.Factory.Name {
		return nil, fmt.Errorf("the new version names the factory %q; stop %q and start the new one", def.Factory.Name, d.def.Factory.Name)
	}
	s, err := d.s.forVersion(def)
	if err != nil {
		return nil, err
	}
	cw, err := s.Validate(def)
	if err != nil {
		return nil, err
	}
	if err := d.checkRunsReach(ctx, cw); err != nil {
		return nil, err
	}
	if err := CheckRemovedStages(ctx, d.eng, cw); err != nil {
		return nil, err
	}
	next, err := s.newDriverOn(ctx, def, cw, d.sd, d.j, d.dl)
	if err != nil {
		return nil, err
	}
	if cap(next.sem) == cap(d.sem) {
		next.sem = d.sem // agents of both versions count toward one limit
	}
	if err := EnsureStages(ctx, next.eng); err != nil {
		next.close(ctx)
		return nil, err
	}
	return next, nil
}

// forVersion is s with the surface config of def.
func (s *Runtime) forVersion(def core.Definition) (*Runtime, error) {
	sc := def.Factory.Surfaces[s.name]
	sc.Type = cmp.Or(sc.Type, s.name)
	if was := cmp.Or(s.cfg.Type, s.name); sc.Type != was {
		return nil, fmt.Errorf("surface %q changes its type from %s to %s, which needs a restart", s.name, was, sc.Type)
	}
	surf, err := s.reg.NewSurface(s.name, sc)
	if err != nil {
		return nil, err
	}
	host, ok := surf.(interface{ runtime() *Runtime })
	if !ok {
		return nil, fmt.Errorf("surface %q hosts no loop", s.name)
	}
	next := host.runtime()
	if cmp.Or(next.cfg.Journal, defaultJournal) != cmp.Or(s.cfg.Journal, defaultJournal) {
		return nil, errors.New("the new version uses another journal, which needs a restart")
	}
	next.logf = s.logf
	return next, nil
}

// runtime is promoted to the surface that embeds s.
func (s *Runtime) runtime() *Runtime { return s }

// knownNodes drops the starts of nodes that the workflow does not have: an older version decided them.
func (d *driver) knownNodes(starts []core.Effect) []core.Effect {
	out := make([]core.Effect, 0, len(starts))
	for _, eff := range starts {
		node := str(eff.Args["node"])
		if _, ok := d.def.Workflow.Nodes[node]; !ok {
			d.s.logf("skip the start of node %s: version %s of the definition has no such node", node, d.def.Version)
			continue
		}
		out = append(out, eff)
	}
	return out
}
