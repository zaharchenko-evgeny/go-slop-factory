package core_test

import (
	"context"
	"errors"
	"maps"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// memJournal keeps deliveries, stored decisions and the effect ledger in memory.
type memJournal struct {
	mu        sync.Mutex
	order     []string
	events    map[string]*memEvent
	applied   map[[2]string]bool
	decisions map[[2]string][]core.Effect
}

type memEvent struct {
	d        core.Delivery
	state    string // pending, done, dead
	attempts int
}

func newMemJournal() *memJournal {
	return &memJournal{events: map[string]*memEvent{}, applied: map[[2]string]bool{}, decisions: map[[2]string][]core.Effect{}}
}

func (m *memJournal) Durable() bool { return true }
func (m *memJournal) Close() error  { return nil }

func (m *memJournal) AcceptEvent(_ context.Context, d core.Delivery) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.events[d.Event.Key]; ok {
		return false, nil
	}
	m.events[d.Event.Key] = &memEvent{d: d, state: "pending"}
	m.order = append(m.order, d.Event.Key)
	return true, nil
}

func (m *memJournal) CompleteEvent(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events[key].state = "done"
	m.dropDecisions(key)
	return nil
}

func (m *memJournal) ForgetEvent(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.events, key)
	m.order = slices.DeleteFunc(m.order, func(k string) bool { return k == key })
	m.dropDecisions(key)
	maps.DeleteFunc(m.applied, func(k [2]string, _ bool) bool { return k[0] == key })
	return nil
}

func (m *memJournal) dropDecisions(root string) {
	for k := range m.decisions {
		if k[0] == root {
			delete(m.decisions, k)
		}
	}
}

func (m *memJournal) FailEvent(_ context.Context, key, _ string, maxAttempts int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.events[key]
	e.attempts++
	if e.attempts >= maxAttempts {
		e.state = "dead"
		m.dropDecisions(key)
	}
	return e.state == "dead", nil
}

func (m *memJournal) PendingEvents(context.Context) ([]core.Delivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []core.Delivery
	for _, k := range m.order {
		if e := m.events[k]; e.state == "pending" {
			out = append(out, e.d)
		}
	}
	return out, nil
}

func (m *memJournal) EffectApplied(_ context.Context, ev, eff string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.applied[[2]string{ev, eff}], nil
}

func (m *memJournal) MarkEffectApplied(_ context.Context, ev, eff string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.applied[[2]string{ev, eff}] = true
	return nil
}

func (m *memJournal) Decision(_ context.Context, root, tick string) ([]core.Effect, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	effs, ok := m.decisions[[2]string{root, tick}]
	return append([]core.Effect(nil), effs...), ok, nil
}

func (m *memJournal) StoreDecision(_ context.Context, root, tick string, effs []core.Effect) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(effs) == 0 {
		delete(m.decisions, [2]string{root, tick})
	} else {
		m.decisions[[2]string{root, tick}] = append([]core.Effect(nil), effs...)
	}
	return nil
}

// flakyTracker counts applies per effect kind and fails a kind while fail[kind] > 0.
type flakyTracker struct {
	stubTracker
	fail  map[string]int
	count map[string]int
}

func (f *flakyTracker) Apply(_ context.Context, eff core.Effect) error {
	if f.fail[eff.Kind] > 0 {
		f.fail[eff.Kind]--
		return errors.New("tracker unavailable")
	}
	f.count[eff.Kind]++
	return nil
}

func testNow() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }

type recordingRuns struct{ started, cancelled []core.Effect }

func (r *recordingRuns) StartRun(_ context.Context, eff core.Effect, _ core.Facts) error {
	r.started = append(r.started, eff)
	return nil
}

func (r *recordingRuns) CancelRun(_ context.Context, eff core.Effect, _ core.Facts) error {
	r.cancelled = append(r.cancelled, eff)
	return nil
}

// twoEffectEngine decides comment.put then label.set for every manual event.
func twoEffectEngine(t *testing.T, fail map[string]int) (*core.Engine, *flakyTracker) {
	t.Helper()
	cw := compile(t, core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Rules: []core.RawRule{{
				ID: "two", On: []string{core.EventManual},
				Do: []map[string]any{{effCommentPut: "hello"}, {effLabelSet: "seen"}},
			}},
		},
	})
	tr := &flakyTracker{stubTracker: stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}},
		fail: fail, count: map[string]int{}}
	eng, err := core.NewEngine(cw, nil, core.EngineOptions{
		Trackers: map[string]core.Tracker{"t": tr},
		Now:      testNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng, tr
}

func manualDelivery(key string) core.Delivery {
	return core.Delivery{Event: core.Event{Key: key, Kind: core.EventManual, Environment: "main", Task: core.TaskRef{Tracker: "t", ID: "T-1"}}}
}

func TestDeliveryReplayAppliesOnlyTheEffectsNotYetApplied(t *testing.T) {
	ctx := context.Background()
	eng, tr := twoEffectEngine(t, map[string]int{effLabelSet: 1})
	q := core.NewDeliveries(newMemJournal())
	dl := manualDelivery("ev-1")

	if fresh, err := q.Accept(ctx, dl); !fresh || err != nil {
		t.Fatal(fresh, err)
	}
	_, err := q.Process(ctx, eng, dl, core.ProcessOpts{})
	if err == nil || tr.count[effCommentPut] != 1 || tr.count[effLabelSet] != 0 {
		t.Fatalf("first attempt: err=%v counts=%v", err, tr.count)
	}
	if retired, err := q.Settle(ctx, dl.Event.Key, err); retired || err != nil {
		t.Fatal(retired, err)
	}

	pending, err := q.Recover(ctx)
	if err != nil || len(pending) != 1 || pending[0].Event.Key != "ev-1" {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	pr, err := q.Process(ctx, eng, pending[0], core.ProcessOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if tr.count[effCommentPut] != 1 || tr.count[effLabelSet] != 1 {
		t.Fatalf("after replay counts = %v, want each effect applied once", tr.count)
	}
	if pr.Tick.Applied != 2 {
		t.Fatalf("a ledger hit must count as applied, got %d", pr.Tick.Applied)
	}
	if _, err := q.Settle(ctx, "ev-1", nil); err != nil {
		t.Fatal(err)
	}
	if pending, _ := q.Recover(ctx); len(pending) != 0 {
		t.Fatalf("completed delivery still pending: %+v", pending)
	}
}

func TestFailingDeliveryStaysPendingUntilRetired(t *testing.T) {
	ctx := context.Background()
	eng, _ := twoEffectEngine(t, map[string]int{effCommentPut: 1 << 20})
	q := core.NewDeliveries(newMemJournal())
	dl := manualDelivery("poison")
	if fresh, err := q.Accept(ctx, dl); !fresh || err != nil {
		t.Fatal(fresh, err)
	}
	if pending, _ := q.Recover(ctx); len(pending) != 0 {
		t.Fatal("a claimed delivery must not be recovered twice")
	}
	for attempt := 1; attempt <= core.MaxDeliveryAttempts; attempt++ {
		_, err := q.Process(ctx, eng, dl, core.ProcessOpts{})
		if err == nil {
			t.Fatal("processing must fail")
		}
		retired, serr := q.Settle(ctx, dl.Event.Key, err)
		if serr != nil || retired != (attempt == core.MaxDeliveryAttempts) {
			t.Fatalf("attempt %d: retired=%v err=%v", attempt, retired, serr)
		}
		pending, _ := q.Recover(ctx)
		if attempt < core.MaxDeliveryAttempts && (len(pending) != 1 || pending[0].Event.Key != "poison") {
			t.Fatalf("attempt %d: pending = %+v", attempt, pending)
		}
		if attempt == core.MaxDeliveryAttempts && len(pending) != 0 {
			t.Fatalf("retired delivery still pending: %+v", pending)
		}
	}
}

func TestSettleAfterShutdownLeavesDeliveryPendingWithoutAnAttempt(t *testing.T) {
	j := newMemJournal()
	q := core.NewDeliveries(j)
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := q.Accept(ctx, manualDelivery("k")); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := q.Settle(ctx, "k", ctx.Err()); err != nil {
		t.Fatal(err)
	}
	pending, _ := q.Recover(context.Background())
	if len(pending) != 1 || j.events["k"].attempts != 0 {
		t.Fatalf("pending = %+v attempts = %d", pending, j.events["k"].attempts)
	}
}

func TestSyntheticEventsBypassTheLedger(t *testing.T) {
	ctx := context.Background()
	eng, tr := twoEffectEngine(t, nil)
	j := newMemJournal()
	probe := manualDelivery("probe|manual|main|t:T-1|open|0").Event
	// The same synthetic key in two drives: both apply, and nothing reaches the ledger.
	for i := 0; i < 2; i++ {
		if _, err := eng.ProcessEvent(ctx, probe, nil, core.ProcessOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	if tr.count[effCommentPut] != 2 || len(j.applied) != 0 {
		t.Fatalf("counts=%v ledger=%v", tr.count, j.applied)
	}
}

func TestRunStartIsHandedOverAgainOnReplay(t *testing.T) {
	ctx := context.Background()
	cw := compile(t, core.Definition{
		Factory: core.FactoryConfig{Name: "f", Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}}},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Nodes:  map[string]core.NodeSpec{"n": {Agent: "a", On: []string{core.EventManual}}},
		},
	})
	eng, err := core.NewEngine(cw, nil, core.EngineOptions{
		Trackers: map[string]core.Tracker{"t": &stubTracker{name: "t", task: core.TaskFacts{ID: "T-1", Tracker: "t", Stage: "open"}}},
		Now:      testNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	q := core.NewDeliveries(newMemJournal())
	dl := manualDelivery("ev")
	runs := &recordingRuns{}
	for i := 0; i < 2; i++ {
		pr, err := q.Process(ctx, eng, dl, core.ProcessOpts{Runs: runs})
		if err != nil || len(pr.Starts) != 1 {
			t.Fatalf("pass %d: starts=%v err=%v", i, pr.Starts, err)
		}
	}
	if len(runs.started) != 2 {
		t.Fatalf("started = %v", runs.started)
	}
}

type closerTracker struct {
	stubTracker
	closed int
}

func (c *closerTracker) Close() error { c.closed++; return nil }

func TestEngineCloseClosesEachCloserOnce(t *testing.T) {
	tr := &closerTracker{stubTracker: stubTracker{name: "t"}}
	eng, err := core.NewEngine(nil, nil, core.EngineOptions{
		Trackers:   map[string]core.Tracker{"t": tr},
		Extensions: map[string]core.Extension{"x": {Value: tr}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Close(); err != nil || tr.closed != 1 {
		t.Fatalf("closed=%d err=%v", tr.closed, err)
	}
}

func TestHaltSuspendsDeliveryUntilItCanResume(t *testing.T) {
	ctx := context.Background()
	q := core.NewDeliveries(newMemJournal())
	d := manualDelivery("paused")
	if fresh, err := q.Accept(ctx, d); err != nil || !fresh {
		t.Fatalf("accept: fresh=%v err=%v", fresh, err)
	}

	for i := 0; i <= core.MaxDeliveryAttempts; i++ {
		halt := &core.HaltError{State: core.HaltState{Halted: true}}
		if retired, err := q.Settle(ctx, d.Event.Key, halt); err != nil || retired {
			t.Fatalf("halted attempt %d: retired=%v err=%v", i, retired, err)
		}
		recovered, err := q.Recover(ctx)
		if err != nil || len(recovered) != 1 || recovered[0].Event.Key != d.Event.Key {
			t.Fatalf("recover halted delivery: %v, %v", recovered, err)
		}
	}

	eng, tracker := twoEffectEngine(t, nil)
	_, err := q.Process(ctx, eng, d, core.ProcessOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Settle(ctx, d.Event.Key, nil); err != nil {
		t.Fatal(err)
	}
	if tracker.count[effCommentPut] != 1 || tracker.count[effLabelSet] != 1 {
		t.Fatalf("applied effects after resume: %v", tracker.count)
	}
	if pending, err := q.Recover(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("recover settled delivery: %v, %v", pending, err)
	}
}

func TestDeliveriesAcceptSameKeyConcurrentlyOnce(t *testing.T) {
	ctx := context.Background()
	j := newMemJournal()
	q := core.NewDeliveries(j)
	const n = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	freshTotal := 0
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fresh, err := q.Accept(ctx, manualDelivery("concurrent-k"))
			if err != nil {
				t.Errorf("Accept: %v", err)
				return
			}
			if fresh {
				mu.Lock()
				freshTotal++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if freshTotal != 1 {
		t.Fatalf("freshTotal = %d, want 1", freshTotal)
	}
}

func TestDeliveriesRecoverDoesNotReturnConcurrentlySettledKey(t *testing.T) {
	ctx := context.Background()
	for iter := range 50 {
		j := newMemJournal()
		q := core.NewDeliveries(j)
		d := manualDelivery("race-k")
		if fresh, err := q.Accept(ctx, d); !fresh || err != nil {
			t.Fatalf("Accept: %v %v", fresh, err)
		}
		var wg sync.WaitGroup
		var recovered []core.Delivery
		var rerr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = q.Settle(ctx, d.Event.Key, nil)
		}()
		go func() {
			defer wg.Done()
			recovered, rerr = q.Recover(ctx)
		}()
		wg.Wait()
		if rerr != nil {
			t.Fatalf("Recover: %v", rerr)
		}
		for _, item := range recovered {
			if item.Event.Key == d.Event.Key {
				t.Fatalf("iter %d: Recover returned settled delivery %q", iter, item.Event.Key)
			}
		}
	}
}

func TestSettleTransientNetworkErrorPreservesRetryBudget(t *testing.T) {
	ctx := context.Background()
	j := newMemJournal()
	q := core.NewDeliveries(j)
	d := manualDelivery("sleep-dns")
	if fresh, err := q.Accept(ctx, d); !fresh || err != nil {
		t.Fatalf("Accept: %v %v", fresh, err)
	}
	dnsErr := &net.DNSError{Err: "no such host", Name: "api.github.com"}
	for i := 0; i <= core.MaxDeliveryAttempts+2; i++ {
		if i > 0 {
			if _, err := q.Recover(ctx); err != nil {
				t.Fatalf("Recover %d: %v", i, err)
			}
		}
		retired, serr := q.Settle(ctx, d.Event.Key, dnsErr)
		if serr != nil || retired {
			t.Fatalf("attempt %d: retired=%v serr=%v, want pending without consuming retries", i, retired, serr)
		}
	}
	pending, err := j.PendingEvents(ctx)
	if err != nil || len(pending) != 1 || pending[0].Event.Key != d.Event.Key {
		t.Fatalf("pending = %+v (err %v), want sleep-dns still pending", pending, err)
	}
}
