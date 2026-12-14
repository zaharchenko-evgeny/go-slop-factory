package local_test

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// readGate holds every ReadTask of task id, across every tracker built on it, until release is
// closed. More than one component reads a task per pass (a drive and the reconcile graph check), so
// the gate holds them all; letting a second reader through would hide the blocked one.
type readGate struct {
	id      string
	once    sync.Once
	blocked chan struct{}
	release chan struct{}
}

type blockingTracker struct {
	core.Tracker
	g *readGate
}

func (b *blockingTracker) ReadTask(ctx context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	if g := b.g; ref.ID == g.id {
		g.once.Do(func() { close(g.blocked) })
		select {
		case <-g.release:
		case <-ctx.Done():
			return core.TaskFacts{}, ctx.Err()
		}
	}
	return b.Tracker.ReadTask(ctx, ref)
}

func (f *fixture) stageOf(id string) string {
	f.t.Helper()
	tr, err := f.reg.NewTracker("plain", core.ProviderConfig{Adapter: "markdown", Config: map[string]any{"path": f.tasksDir}})
	if err != nil {
		f.t.Fatal(err)
	}
	tf, err := tr.ReadTask(context.Background(), core.TaskRef{Tracker: "plain", ID: id})
	if err != nil {
		f.t.Fatal(err)
	}
	return tf.Stage
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func startDaemon(t *testing.T, f *fixture) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.surf.Start(ctx, f.sync(), core.StartOpts{Foreground: true}) }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stop)
	return stop
}

func TestSlowTrackerReadForOneTaskDoesNotStallAnother(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Slow", "todo")
	g := &readGate{id: "T-1", blocked: make(chan struct{}), release: make(chan struct{})}
	f.reg.RegisterTracker("blocking", func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		inner, err := f.reg.NewTracker(name, core.ProviderConfig{Adapter: "markdown", BaseDir: pc.BaseDir, Config: pc.Config})
		return &blockingTracker{Tracker: inner, g: g}, err
	})
	f.def.Factory.Trackers["tasks"] = core.ProviderConfig{Adapter: "blocking", Config: map[string]any{"path": f.tasksDir}}
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Waiting: map[string]core.WaitingStageSpec{"todo": {Wait: "false"}}},
		Rules: []core.RawRule{{ID: "advance", On: []string{core.EventStageChanged, core.EventScheduleTick},
			When: "task.stage == 'todo'", Do: effects{{"stage.set": "done"}}}},
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(g.release) }) }
	stop := startDaemon(t, f)
	t.Cleanup(release) // runs before the daemon's cleanup, so a failing test still lets it stop

	select {
	case <-g.blocked:
	case <-time.After(15 * time.Second):
		t.Fatal("the daemon never read T-1")
	}
	f.writeTask("T-2", "Fast", "todo") // created only now, so its drive cannot run before T-1 blocks
	waitFor(t, "T-2 did not advance while the tracker was blocked reading T-1", func() bool { return f.stageOf("T-2") == "done" })
	if got := f.stageOf("T-1"); got != "todo" {
		t.Fatalf("T-1 moved while its read was blocked: %q", got)
	}
	release()
	waitFor(t, "T-1 did not advance after its read returned", func() bool { return f.stageOf("T-1") == "done" })
	stop()
}

func TestTaskLockedByAnotherDriver(t *testing.T) {
	f := newFixture(t, devScript)
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := sd.AcquireTaskLock("tasks", "T-1")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()

	_, err = f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{})
	if !errors.Is(err, statekit.ErrTaskLocked) || !strings.Contains(err.Error(), "pid "+strconv.Itoa(os.Getpid())) {
		t.Fatalf("RunTask on a locked task: %v", err)
	}
	if st := f.task().Stage; st != "in-dev" || len(f.runs()) != 0 || f.pr() != nil {
		t.Fatalf("RunTask applied something: stage %q runs %+v pr %+v", st, f.runs(), f.pr())
	}
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{DryRun: true}); err != nil {
		t.Fatalf("dry run must not need the lock: %v", err)
	}

	stop := startDaemon(t, f)
	time.Sleep(300 * time.Millisecond) // several 50ms passes
	if st := f.task().Stage; st != "in-dev" || len(f.runs()) != 0 {
		t.Fatalf("daemon drove a locked task: stage %q runs %+v", st, f.runs())
	}
	lock.Release()
	waitFor(t, "daemon did not drive the task after its lock was released", func() bool { return f.task().Stage == "done" })
	stop()
}

func TestDaemonStartKeepsRunsOfTasksLockedByAnotherDriver(t *testing.T) {
	f := newFixture(t, devScript)
	f.slowPoll()
	ctx := context.Background()
	if err := f.surf.Apply(ctx, f.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	sd, _ := statekit.NewStateDir(f.def.Factory.Name)
	j := openSqlite(t, f.reg, sd.File(statekit.DefaultJournalFile))
	for _, id := range []string{"T-8", "T-9"} {
		rec := runtimekit.RunRecord{RunID: core.RunID("run-" + id), Factory: "testfactory", Environment: "main", Tracker: "tasks", TaskID: id, Node: "dev", State: core.RunStateRunning}
		if ok, err := j.ClaimRun(ctx, rec); err != nil || !ok {
			t.Fatalf("claim: %v %v", ok, err)
		}
	}
	j.Close()
	lock, err := sd.AcquireTaskLock("tasks", "T-9") // a live `factory run` of T-9
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()

	stop := startDaemon(t, f)
	runState := func(id core.RunID) core.RunState {
		for _, r := range f.runs() {
			if r.RunID == id {
				return r.State
			}
		}
		return ""
	}
	waitFor(t, "the stale run of T-8 was not marked lost", func() bool { return runState("run-T-8") == core.RunStateLost })
	stop()
	if st := runState("run-T-9"); st != core.RunStateRunning {
		t.Fatalf("run of the locked task T-9 = %q, want running", st)
	}
}
