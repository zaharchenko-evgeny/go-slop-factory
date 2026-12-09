package local_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

func TestJournalThatStoresNothingIsRefused(t *testing.T) {
	f := newFixture(t, devScript)
	if err := f.reg.Register(none.Plugin()); err != nil {
		t.Fatal(err)
	}
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = none.Name
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	want := `journal "none" stores nothing across restarts`
	errs := []error{surf.Apply(ctx, f.def, core.Plan{})}
	_, err = surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{})
	errs = append(errs, err)
	_, err = surf.Submit(ctx, f.def, core.Delivery{Event: core.Event{Key: "k", Kind: core.EventManual, Task: f.ref()}})
	errs = append(errs, err)
	for i, err := range errs {
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), `use journal "sqlite"`) {
			t.Fatalf("call %d: err = %v", i, err)
		}
	}
}

// settleLog wraps the journal of every driver and records how each delivery was settled.
type settleLog struct {
	mu        sync.Mutex
	failed    map[string]int
	completed map[string]bool
}

type loggedJournal struct {
	Journal
	log *settleLog
}

func (j loggedJournal) FailEvent(ctx context.Context, key, reason string, max int) (bool, error) {
	j.log.mu.Lock()
	j.log.failed[key]++
	j.log.mu.Unlock()
	return j.Journal.FailEvent(ctx, key, reason, max)
}

func (j loggedJournal) CompleteEvent(ctx context.Context, key string) error {
	j.log.mu.Lock()
	j.log.completed[key] = true
	j.log.mu.Unlock()
	return j.Journal.CompleteEvent(ctx, key)
}

// logSettles rebuilds the surface on a journal that records every settle in the returned log.
func (f *fixture) logSettles() *settleLog {
	f.t.Helper()
	log := &settleLog{failed: map[string]int{}, completed: map[string]bool{}}
	f.reg.RegisterJournal("logged", func(_ string, cfg core.JournalConfig) (core.DeliveryJournal, error) {
		j, err := f.reg.NewJournal("sqlite", cfg)
		return loggedJournal{Journal: fullJournal(j), log: log}, err
	})
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = "logged"
	f.def.Factory.Surfaces["local"] = cfg
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	f.surf = surf
	return log
}

func TestFailedCompletionDoesNotCancelItsSibling(t *testing.T) {
	f := newFixture(t, devScript)
	f.reg.RegisterDomain(core.Domain{Name: "test-boom", Effects: []core.EffectSpec{{Kind: "boom", DefaultTarget: "task"}}})
	log := f.logSettles()
	f.def.Factory.Agents["fast"] = core.AgentSpec{Role: "dev", Harness: "shell",
		Settings: map[string]any{"command": `printf '{"outcome":"done"}' > "$FACTORY_OUT/outcome.json"`}}
	// slow finishes only after fast's completion failed, so slow's stage.set can never supersede fast.
	gate := filepath.Join(t.TempDir(), "fast-settled")
	f.def.Factory.Agents["slow"] = core.AgentSpec{Role: "dev", Harness: "shell",
		Settings: map[string]any{"command": `for i in $(seq 600); do [ -e "` + gate + `" ] && break; sleep 0.05; done; printf '{"outcome":"done"}' > "$FACTORY_OUT/outcome.json"`}}
	go func() {
		for i := 0; i < 600; i++ {
			log.mu.Lock()
			settled := len(log.failed) > 0
			log.mu.Unlock()
			if settled {
				_ = os.WriteFile(gate, nil, 0o644)
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "fast", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{
			"fast": {Agent: "fast", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"boom": map[string]any{}}}}}},
			"slow": {Agent: "slow", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:slow"}, {"stage.set": "done"}}}}},
		},
	}

	_, err := f.surf.RunTask(context.Background(), f.def, f.ref(), core.RunOpts{})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("the drive must return the failed completion's error, got %v", err)
	}
	if task := f.task(); task.Stage != "done" || !trackerkit.HasLabel(task, "done:slow") {
		t.Fatalf("the sibling's outcome must apply: stage %q labels %v", task.Stage, trackerkit.Labels(task))
	}
	key := map[string]string{}
	for _, r := range f.runs() {
		if r.State != core.RunStateSucceeded {
			t.Fatalf("run %s of %s = %s (%s)", r.RunID, r.Node, r.State, r.Note)
		}
		key[r.Node] = core.EffectKey(core.EventRunFinished, string(r.RunID))
	}
	if len(key) != 2 {
		t.Fatalf("runs = %+v", f.runs())
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if !log.completed[key["slow"]] || log.failed[key["slow"]] != 0 {
		t.Fatalf("slow's delivery: completed %v, failed attempts %d", log.completed[key["slow"]], log.failed[key["slow"]])
	}
	if log.completed[key["fast"]] || log.failed[key["fast"]] != 1 {
		t.Fatalf("fast's delivery: completed %v, failed attempts %d", log.completed[key["fast"]], log.failed[key["fast"]])
	}
}

// Submit launches no agent: a delivery that decided a run.start stays pending, and RunTask resumes
// it, launches the run and completes it.
func TestSubmitLeavesRunStartPendingForRunTask(t *testing.T) {
	f := newFixture(t, devScript)
	log := f.logSettles()
	f.writeTask("T-1", "Add main", "idle")
	f.def.Factory.Agents["bot"] = core.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}}
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Waiting: map[string]core.WaitingStageSpec{"idle": {Wait: "false"}}},
		Rules:  []core.RawRule{{ID: "seen", On: []string{core.EventManual}, When: `true`, Do: effects{{"label.set": "seen"}}}},
		Nodes: map[string]core.NodeSpec{"bot": {Agent: "bot", On: []string{core.EventManual}, When: `task.stage == "idle"`, Config: map[string]any{"output": "read-only"},
			Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}}},
	}
	ctx := context.Background()
	res, err := f.surf.Submit(ctx, f.def, core.Delivery{Event: core.Event{Key: "m-1", Kind: core.EventManual, Task: f.ref()}})
	if err != nil || !res.Queued || res.Tick == nil {
		t.Fatalf("Submit = %+v, %v; want queued with its tick", res, err)
	}
	if !trackerkit.HasLabel(f.task(), "seen") || len(f.runs()) != 0 {
		t.Fatalf("Submit must apply the effects and launch nothing: labels %v runs %+v", trackerkit.Labels(f.task()), f.runs())
	}
	log.mu.Lock()
	if log.completed["m-1"] || log.failed["m-1"] != 0 {
		t.Fatalf("a delivery with runs to launch must stay pending: %+v", log)
	}
	log.mu.Unlock()

	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if n := succeeded(f.runs(), "bot", "T-1"); n != 1 || f.task().Stage != "done" {
		t.Fatalf("bot ran %d times, stage %q; want one run and done", n, f.task().Stage)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if !log.completed["m-1"] {
		t.Fatal("RunTask must complete the pending delivery it drove")
	}
}

func TestFailedTasklessCompletionDoesNotCancelItsSibling(t *testing.T) {
	f := newFixture(t, devScript)
	f.reg.RegisterDomain(core.Domain{Name: "test-boom", Effects: []core.EffectSpec{{Kind: "boom", DefaultTarget: "task"}}})
	log := f.logSettles()
	f.slowPoll()
	f.writeTask("T-1", "Add main", "done")
	f.def.Factory.Config = map[string]any{"webhooks": map[string]any{"deploy": map[string]any{}}}
	f.def.Factory.Agents["fast"] = core.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}}
	f.def.Factory.Agents["slow"] = core.AgentSpec{Role: "dev", Harness: "shell",
		Settings: map[string]any{"command": `sleep 1; printf '{"outcome":"done"}' > "$FACTORY_OUT/outcome.json"`}}
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}},
		Nodes: map[string]core.NodeSpec{
			// boom has no task to apply to, so processing fast's run.finished fails.
			"fast": {Agent: "fast", Config: map[string]any{"webhook": "deploy", "output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"boom": map[string]any{}}}}}},
			"slow": {Agent: "slow", Config: map[string]any{"webhook": "deploy", "output": "read-only"}},
		},
	}
	src := &fakeSource{ran: make(chan struct{}), evs: []core.Event{triggerkit.ParseWebhookEvent("deploy", map[string]any{}, "deploy-1", time.Now().UTC())}}
	key := map[string]string{}
	runDaemon(t, f, src, "both runs did not settle", func(runs []runtimekit.RunRecord) bool {
		for _, r := range runs {
			key[r.Node] = core.EffectKey(core.EventRunFinished, string(r.RunID))
		}
		log.mu.Lock()
		defer log.mu.Unlock()
		return log.completed[key["slow"]] && log.failed[key["fast"]] > 0
	})
	if n := succeeded(f.runs(), "slow", ""); n != 1 {
		t.Fatalf("slow must finish after fast's completion failed: %+v", f.runs())
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.failed[key["slow"]] != 0 || log.completed[key["fast"]] {
		t.Fatalf("each run.finished settles with its own result: %+v", log)
	}
}

// An agent without a role is a scripted node: it runs with no prompt, skills or MCP servers.
func TestAgentWithoutRoleRunsAsScriptedNode(t *testing.T) {
	f := newFixture(t, devScript)
	f.def.Factory.Agents["script"] = core.AgentSpec{Harness: "shell", Settings: map[string]any{"command": doneScript}}
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "script", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{"script": {Agent: "script", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
			Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}}},
	}
	if _, err := f.surf.RunTask(context.Background(), f.def, f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if n := succeeded(f.runs(), "script", "T-1"); n != 1 || f.task().Stage != "done" {
		t.Fatalf("script ran %d times, stage %q: %+v", n, f.task().Stage, f.runs())
	}
}

// A run refused because a human took the task lease never started. The run.finished whose tick
// decided it must stay pending, so a later drive launches the run; it must not settle complete.
func TestRunRefusedByLeaseKeepsItsDeliveryPending(t *testing.T) {
	f := newFixture(t, devScript)
	log := f.logSettles()
	gate := filepath.Join(t.TempDir(), "lease-taken")
	f.def.Factory.Agents["first"] = core.AgentSpec{Role: "dev", Harness: "shell",
		Settings: map[string]any{"command": `for i in $(seq 600); do [ -e "` + gate + `" ] && break; sleep 0.05; done; ` + doneScript}}
	f.def.Factory.Agents["second"] = core.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}}
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Working: map[string]core.WorkingStageSpec{
			"in-dev": {Node: "first", Timeout: "1h"}, "in-review": {Node: "second", Timeout: "1h"}}},
		Nodes: map[string]core.NodeSpec{
			"first": {Agent: "first", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "in-review"}}}}},
			"second": {Agent: "second", On: []string{core.EventStageChanged}, When: `task.stage == "in-review"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
		},
	}
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	driven := make(chan error, 1)
	go func() {
		_, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{})
		driven <- err
	}()
	waitFor(t, "first run did not start", func() bool {
		if _, err := os.Stat(sd.File(statekit.DefaultJournalFile)); err != nil {
			return false
		}
		return len(f.runs()) == 1
	})
	ref := f.ref()
	if _, err := sd.AcquireLease(statekit.Lease{Tracker: ref.Tracker, TaskID: ref.ID}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gate, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := <-driven; err != nil {
		t.Fatal(err)
	}
	runs := f.runs()
	if len(runs) != 1 {
		t.Fatalf("the leased task must not start the second run: %+v", runs)
	}
	log.mu.Lock()
	settled := log.completed[core.EffectKey(core.EventRunFinished, string(runs[0].RunID))]
	log.mu.Unlock()
	if settled {
		t.Fatal("run.finished settled complete although the run it decided was refused")
	}

	if released, err := sd.ReleaseLease(ref.Tracker, ref.ID); !released || err != nil {
		t.Fatalf("release lease: %v, %v", released, err)
	}
	if _, err := f.surf.RunTask(ctx, f.def, f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if f.task().Stage != "done" || succeeded(f.runs(), "second", "T-1") != 1 {
		t.Fatalf("stage %q, runs %+v: the released task must run the second node", f.task().Stage, f.runs())
	}
}

// settleAfterRecover settles every pending delivery right after the first Recover reads them,
// as another process would between the daemon's Recover and its task lock.
type settleAfterRecover struct {
	Journal
	once atomic.Bool
}

func (j *settleAfterRecover) PendingEvents(ctx context.Context) ([]core.Delivery, error) {
	pending, err := j.Journal.PendingEvents(ctx)
	if err != nil || len(pending) == 0 || !j.once.CompareAndSwap(false, true) {
		return pending, err
	}
	for _, dl := range pending {
		if err := j.Journal.CompleteEvent(ctx, dl.Event.Key); err != nil {
			return nil, err
		}
	}
	return pending, nil
}

func TestRecoveredDeliverySettledElsewhereIsNotDriven(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Add main", "idle")
	f.def.Factory.Agents["bot"] = core.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}}
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Waiting: map[string]core.WaitingStageSpec{"idle": {Wait: "false"}}},
		Nodes: map[string]core.NodeSpec{"bot": {Agent: "bot", On: []string{core.EventManual}, When: `task.stage == "idle"`, Config: map[string]any{"output": "read-only"},
			Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}}},
	}
	ctx := context.Background()
	if res, err := f.surf.Submit(ctx, f.def, core.Delivery{Event: core.Event{Key: "m-1", Kind: core.EventManual, Task: f.ref()}}); err != nil || !res.Queued {
		t.Fatalf("Submit = %+v, %v; want it queued with its run.start pending", res, err)
	}
	f.reg.RegisterJournal("settle-after-recover", func(_ string, cfg core.JournalConfig) (core.DeliveryJournal, error) {
		j, err := f.reg.NewJournal("sqlite", cfg)
		return &settleAfterRecover{Journal: fullJournal(j)}, err
	})
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = "settle-after-recover"
	f.def.Factory.Surfaces["local"] = cfg
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.surf = surf
	f.slowPoll()
	stop := startDaemon(t, f)
	time.Sleep(2 * time.Second)
	stop()
	if runs := f.runs(); len(runs) != 0 {
		t.Fatalf("the daemon drove a delivery that another process had settled: %+v", runs)
	}
}

// A retried submit of the same event, for instance after a lost reply, succeeds and applies nothing twice.
func TestSubmitOfAnAcceptedKeyIsIdempotent(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Add main", "idle")
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Waiting: map[string]core.WaitingStageSpec{"idle": {Wait: "false"}}},
		Rules:  []core.RawRule{{ID: "seen", On: []string{core.EventManual}, When: `true`, Do: effects{{"label.set": "seen"}}}},
	}
	ctx := context.Background()
	d := core.Delivery{Event: core.Event{Key: "m-1", Kind: core.EventManual, Task: f.ref()}}
	if _, err := f.surf.Submit(ctx, f.def, d); err != nil {
		t.Fatal(err)
	}
	res, err := f.surf.Submit(ctx, f.def, d)
	if err != nil {
		t.Fatalf("retried Submit = %+v, %v; want success", res, err)
	}
	if res.Tick != nil {
		t.Fatalf("the duplicate must apply nothing, got tick %+v", res.Tick)
	}
}
