package orchestratorkit

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/workspacekit"
)

// maxIterations caps one drive: a task that keeps producing new effects is a workflow bug.
const maxIterations = 20

const failedOutcome = "failed"

var errTaskLeased = errors.New("task is leased locally")

// errStarted reports a run.start whose key a run already holds in the journal: it is not run again.
var errStarted = errors.New("run.start key already ran")

// Journal is what the runtime needs from its journal plugin: the delivery inbox and ledger, and
// the run store.
type Journal interface {
	core.DeliveryJournal
	runtimekit.RunStore
}

// stageEntriesOf is j as the engine's stage-entry reader, when the journal records entries.
func stageEntriesOf(j Journal) core.StageEntryJournal {
	se, _ := j.(core.StageEntryJournal)
	return se
}

// driver holds everything one RunTask call or one daemon needs to move tasks along.
type driver struct {
	s        *Runtime
	def      core.Definition
	cw       *core.CompiledWorkflow
	eng      *core.Engine
	obs      core.Observer
	sd       *statekit.StateDir
	j        Journal
	dl       *core.Deliveries
	rsCloser io.Closer
	ex       runtimekit.Executor
	exName   string
	wm       *workspacekit.Manager
	embedded map[string][]byte
	sem      chan struct{} // bounds concurrent agent executions across tasks and parallel nodes

	toolsMu sync.Mutex // serializes cold host tool installation
}

func (s *Runtime) newDriver(ctx context.Context, def core.Definition, cw *core.CompiledWorkflow, sd *statekit.StateDir) (_ *driver, err error) {
	d := &driver{s: s, def: def, cw: cw, sd: sd}
	defer func() {
		if err != nil {
			d.close(ctx)
		}
	}()
	d.obs, err = observerkit.Open(ctx, def, s.reg)
	if err != nil {
		return nil, err
	}
	d.j, err = s.OpenJournal(sd)
	if err != nil {
		return nil, err
	}
	d.dl = core.NewDeliveries(d.j)
	var stats core.RunStatsProvider
	stats, d.rsCloser, err = s.OpenRunStats(ctx, cw, d.j)
	if err != nil {
		return nil, err
	}
	d.eng, err = core.NewEngine(cw, s.reg, core.EngineOptions{
		Observer:     d.obs,
		RunStats:     stats,
		CheckHalt:    d.readHalt,
		StageEntries: stageEntriesOf(d.j),
	})
	if err != nil {
		return nil, err
	}
	d.ex, d.exName, err = s.newExecutor(def)
	if err != nil {
		return nil, err
	}
	d.embedded, err = runtimekit.NodeEmbeddedSkillFiles()
	if err != nil {
		return nil, err
	}
	d.wm = common.ManagerFor(sd.Root(), s.cfg.WorktreeRoot)
	d.sem = make(chan struct{}, max(1, s.cfg.MaxParallel))
	return d, nil
}

func (d *driver) close(ctx context.Context) {
	var errs []error
	if d.eng != nil {
		errs = append(errs, d.eng.Close())
	}
	if d.rsCloser != nil {
		errs = append(errs, d.rsCloser.Close())
	}
	if d.j != nil {
		errs = append(errs, d.j.Close())
	}
	if d.obs != nil {
		errs = append(errs, core.CloseObserver(ctx, d.obs))
	}
	if err := errors.Join(errs...); err != nil {
		d.s.logf("close driver: %v", err)
	}
}

func (d *driver) readHalt(ctx context.Context) (core.HaltState, error) {
	if err := ctx.Err(); err != nil {
		return core.HaltState{}, err
	}
	return d.sd.ReadHalt()
}

func (d *driver) checkHalt(ctx context.Context, effectKey string) error {
	return core.CheckHalt(ctx, d.readHalt, effectKey)
}

func (d *driver) identify(nodeName string) runtimekit.RunIdentity {
	return runtimekit.ResolveRunIdentity(d.def, d.s.cfg.Harness, nodeName)
}

// settle ends one attempt of a delivery this driver claimed; see core.Deliveries.Settle.
func (d *driver) settle(ctx context.Context, key string, err error) {
	retired, serr := d.dl.Settle(ctx, key, err)
	if serr != nil {
		d.s.logf("settle event %s: %v", key, serr)
	}
	if retired {
		d.s.logf("event %s retired after %d failed attempts: %v", key, core.MaxDeliveryAttempts, err)
	}
}

// stillPending reports whether another process left the delivery pending. A caller that holds the
// task lock uses it to skip a delivery that was recovered before the lock was taken: another
// process may have settled it in between. An unreadable journal counts as not pending, so the
// delivery stays for the next pass.
func (d *driver) stillPending(ctx context.Context, key string) bool {
	pending, err := d.j.PendingEvents(ctx)
	if err != nil {
		d.s.logf("check delivery %s is pending: %v", key, err)
		return false
	}
	for _, dl := range pending {
		if dl.Event.Key == key {
			return true
		}
	}
	return false
}

func newRunID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "run-" + time.Now().UTC().Format("20060102T150405") + "-" + hex.EncodeToString(b[:])
}

func runFinishedKey(id core.RunID) string { return core.EffectKey(core.EventRunFinished, string(id)) }

// envNames lists the factory's environments with scoped environments before unscoped catch-alls.
func (d *driver) envNames() []string {
	return core.OrderedEnvironments(d.def.Factory.Environments)
}

// taskForBranch finds the active task in envs whose PR branch is branch.
func (d *driver) taskForBranch(ctx context.Context, envs []string, branch string) (string, core.TaskRef, bool) {
	for _, envName := range envs {
		env := d.def.Factory.Environments[envName]
		tr, ok := d.eng.Tracker(env.Tracker)
		if !ok {
			continue
		}
		refs, err := tr.ListActive(ctx, env.Scope)
		if err != nil {
			d.s.logf("list active %s/%s: %v", envName, env.Tracker, err)
			continue
		}
		for _, ref := range refs {
			if tf, err := tr.ReadTask(ctx, ref); err == nil && vcs.CanonicalBranch(d.eng.Workflow().Definition, envName, tf) == branch {
				return envName, ref, true
			}
		}
	}
	return "", core.TaskRef{}, false
}

// runControl applies run.start and run.cancel for one drive: starts are only collected into
// ProcessResult.Starts and launched by the drive; cancels reach the runs of rs (may be nil).
type runControl struct {
	d  *driver
	rs *runSet
}

func (runControl) StartRun(context.Context, core.Effect, core.Facts) error { return nil }

func (c runControl) CancelRun(ctx context.Context, eff core.Effect, facts core.Facts) error {
	return c.d.cancelRuns(ctx, c.rs, eff, facts)
}

// processEvent drains a synthetic event (a probe) and its derived domain events. It needs no
// stage-entry wiring: the engine reads the count for every tick from the journal it was built with.
func (d *driver) processEvent(ctx context.Context, ev core.Event, opts core.ProcessOpts, rs *runSet) (*core.ProcessResult, error) {
	opts.Runs = runControl{d: d, rs: rs}
	return d.eng.ProcessEvent(ctx, ev, nil, opts)
}

// processDelivery drains a durable delivery through the delivery module.
func (d *driver) processDelivery(ctx context.Context, dl core.Delivery, opts core.ProcessOpts, rs *runSet) (*core.ProcessResult, error) {
	opts.Runs = runControl{d: d, rs: rs}
	return d.dl.Process(ctx, d.eng, dl, opts)
}

// cancelRuns applies run.cancel: args run_id, else node (or the shorthand value), else every run of
// the task. Runs of rs are cancelled through their context (execRun records them cancelled); active
// journal runs outside rs are stopped on the executor and marked cancelled here.
func (d *driver) cancelRuns(ctx context.Context, rs *runSet, eff core.Effect, facts core.Facts) error {
	runID := str(eff.Args["run_id"])
	node := firstNonEmpty(str(eff.Args["node"]), str(eff.Args["value"]))
	if runID == "" && facts.Task.ID == "" {
		return nil // no run and no task to scope the cancel to
	}
	active, err := d.j.ListActiveRuns(ctx)
	if err != nil {
		return err
	}
	current := core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
	for _, r := range active {
		if runID != "" && string(r.RunID) != runID ||
			runID == "" && (r.Tracker != facts.Task.Tracker || r.TaskID != facts.Task.ID) ||
			node != "" && r.Node != node {
			continue
		}
		if rs != nil && rs.cancelRun(r.RunID) {
			continue
		}
		if err := d.cancelRun(ctx, r, current); err != nil {
			return err
		}
	}
	if runID == "" && rs != nil {
		rs.Cancel(node) // runs still queued on the semaphore have no journal record yet
	}
	return nil
}

// CancelTaskRuns applies a run.cancel effect from outside a running driver (for example, `factory
// outcome` inside a sibling agent run) by opening the surface's journal and stopping matching
// active runs via their recorded process groups.
func CancelTaskRuns(ctx context.Context, def core.Definition, surfaceName string, reg *core.Registry, eff core.Effect, facts core.Facts) error {
	sc, ok := def.Factory.Surfaces[surfaceName]
	if !ok {
		return fmt.Errorf("unknown surface %q", surfaceName)
	}
	var cfg Config
	cfg.SurfaceConfig = sc
	if err := sc.Decode(&cfg); err != nil {
		return fmt.Errorf("decode surface %q: %w", surfaceName, err)
	}
	rt, err := New(Options{Name: surfaceName, Config: cfg, Registry: reg, DefaultExecutorType: "worktree", Logf: func(string, ...any) {}})
	if err != nil {
		return err
	}
	cw, err := rt.Validate(def)
	if err != nil {
		return err
	}
	sd, err := rt.StateDir(def)
	if err != nil {
		return err
	}
	d, err := rt.newDriver(ctx, def, cw, sd)
	if err != nil {
		return err
	}
	defer d.close(ctx)
	return d.cancelRuns(ctx, nil, eff, facts)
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

func str(v any) string {
	s, _ := v.(string)
	return s
}
