package local_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// pollLog records the watermark of every Poll.
type pollLog struct {
	mu     sync.Mutex
	sinces []time.Time
}

func (p *pollLog) polls() []time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]time.Time(nil), p.sinces...)
}

// pollRecorder returns the same event from every Poll and logs the watermark it was asked for.
type pollRecorder struct {
	core.Tracker
	log *pollLog
}

func (r pollRecorder) Poll(_ context.Context, _ map[string]string, since time.Time) ([]core.Event, error) {
	r.log.mu.Lock()
	defer r.log.mu.Unlock()
	r.log.sinces = append(r.log.sinces, since)
	return []core.Event{{Key: "poll-1", Kind: core.EventManual, Task: core.TaskRef{Tracker: "tasks", ID: "T-1"}}}, nil
}

// failFirstAccept fails the first AcceptEvent of key and counts the accepts that stored it.
type failFirstAccept struct {
	Journal
	key    string
	mu     sync.Mutex
	failed bool
	stored int
}

func (f *failFirstAccept) AcceptEvent(ctx context.Context, d core.Delivery) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d.Event.Key == f.key && !f.failed {
		f.failed = true
		return false, errors.New("journal busy")
	}
	fresh, err := f.Journal.AcceptEvent(ctx, d)
	if fresh && d.Event.Key == f.key {
		f.stored++
	}
	return fresh, err
}

func (f *failFirstAccept) storedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stored
}

func TestAcceptErrorKeepsThePollWatermark(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Add main", "done") // nothing to drive
	rec := &pollLog{}
	f.reg.RegisterTracker("recording", func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		inner, err := f.reg.NewTracker(name, core.ProviderConfig{Adapter: "markdown", BaseDir: pc.BaseDir, Config: pc.Config})
		return pollRecorder{Tracker: inner, log: rec}, err
	})
	f.def.Factory.Trackers["tasks"] = core.ProviderConfig{Adapter: "recording", Config: map[string]any{"path": f.tasksDir}}
	j := &failFirstAccept{key: "poll-1"}
	f.reg.RegisterJournal("flaky", func(kind string, cfg core.JournalConfig) (core.DeliveryJournal, error) {
		inner, err := f.reg.NewJournal("sqlite", cfg)
		j.Journal = fullJournal(inner)
		return j, err
	})
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = "flaky"
	f.def.Factory.Surfaces["local"] = cfg
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.surf = surf

	stop := startDaemon(t, f)
	waitFor(t, "the watermark never advanced", func() bool { return len(rec.polls()) >= 3 })
	stop()
	polls := rec.polls()
	if !polls[0].IsZero() || !polls[1].IsZero() {
		t.Fatalf("a poll whose event was not accepted must not move the watermark: %v", polls)
	}
	if polls[2].IsZero() || j.storedCount() != 1 {
		t.Fatalf("the next poll must accept the event and advance: polls %v stored %d", polls, j.storedCount())
	}
}

type activeTrackerState struct {
	mu        sync.Mutex
	polls     int
	listCalls int
	events    []core.Event
	failGet   bool
	getCalls  int
}

type activeCountTracker struct {
	core.Tracker
	st *activeTrackerState
}

func (a *activeCountTracker) Poll(_ context.Context, _ map[string]string, _ time.Time) ([]core.Event, error) {
	a.st.mu.Lock()
	defer a.st.mu.Unlock()
	a.st.polls++
	ev := a.st.events
	a.st.events = nil
	return ev, nil
}

func (a *activeCountTracker) ListActive(ctx context.Context, scope map[string]string) ([]core.TaskRef, error) {
	a.st.mu.Lock()
	a.st.listCalls++
	a.st.mu.Unlock()
	return a.Tracker.ListActive(ctx, scope)
}

func (a *activeCountTracker) ReadTask(ctx context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	a.st.mu.Lock()
	a.st.getCalls++
	fail := a.st.failGet
	a.st.mu.Unlock()
	if fail {
		return core.TaskFacts{}, errors.New("permanent read failure")
	}
	return a.Tracker.ReadTask(ctx, ref)
}

func TestReconcileIntervalGatesListActiveWhilePollingEvents(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Waiting", "done")
	st := &activeTrackerState{}
	f.reg.RegisterTracker("counting", func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		inner, err := f.reg.NewTracker(name, core.ProviderConfig{Adapter: "markdown", BaseDir: pc.BaseDir, Config: pc.Config})
		return &activeCountTracker{Tracker: inner, st: st}, err
	})
	f.def.Factory.Trackers["tasks"] = core.ProviderConfig{Adapter: "counting", Config: map[string]any{"path": f.tasksDir}}
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Config["poll_interval"] = "20ms"
	cfg.Config["reconcile_interval"] = "1h"
	f.def.Factory.Surfaces["local"] = cfg
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.surf = surf

	stop := startDaemon(t, f)
	waitFor(t, "daemon did not run 4 poll ticks", func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.polls >= 4
	})
	stop()

	st.mu.Lock()
	polls, lists := st.polls, st.listCalls
	st.mu.Unlock()
	if polls < 4 {
		t.Fatalf("polls = %d, want >= 4", polls)
	}
	if lists != 1 {
		t.Fatalf("ListActive calls = %d across %d polls with reconcile_interval=1h, want 1", lists, polls)
	}
}

func TestReconcileErrorBacksOffUntilDurableEvent(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Broken", "ready")
	st := &activeTrackerState{failGet: true}
	f.reg.RegisterTracker("failing", func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		inner, err := f.reg.NewTracker(name, core.ProviderConfig{Adapter: "markdown", BaseDir: pc.BaseDir, Config: pc.Config})
		return &activeCountTracker{Tracker: inner, st: st}, err
	})
	f.def.Factory.Trackers["tasks"] = core.ProviderConfig{Adapter: "failing", Config: map[string]any{"path": f.tasksDir}}
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Config["poll_interval"] = "20ms"
	cfg.Config["reconcile_interval"] = "20ms"
	f.def.Factory.Surfaces["local"] = cfg
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.surf = surf

	stop := startDaemon(t, f)
	waitFor(t, "daemon did not run 10 reconcile passes", func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.listCalls >= 10 && st.getCalls >= 1
	})
	st.mu.Lock()
	lists, getsAfterBackoff := st.listCalls, st.getCalls
	st.mu.Unlock()
	if getsAfterBackoff >= lists {
		stop()
		t.Fatalf("expected reconcile backoff to suppress retries: getCalls=%d across listCalls=%d", getsAfterBackoff, lists)
	}
	stop()
}

func TestDurableEventBypassesLongReconcileBackoff(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Broken", "ready")
	st := &activeTrackerState{failGet: true}
	f.reg.RegisterTracker("failing-long", func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		inner, err := f.reg.NewTracker(name, core.ProviderConfig{Adapter: "markdown", BaseDir: pc.BaseDir, Config: pc.Config})
		return &activeCountTracker{Tracker: inner, st: st}, err
	})
	f.def.Factory.Trackers["tasks"] = core.ProviderConfig{Adapter: "failing-long", Config: map[string]any{"path": f.tasksDir}}
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Config["poll_interval"] = "20ms"
	cfg.Config["reconcile_interval"] = "30s"
	f.def.Factory.Surfaces["local"] = cfg
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.surf = surf

	stop := startDaemon(t, f)
	waitFor(t, "initial reconcile failure did not run", func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.getCalls >= 1 && st.polls >= 3
	})
	st.mu.Lock()
	before := st.getCalls
	st.failGet = false
	st.events = []core.Event{{Key: "ev-wake", Kind: core.EventManual, Task: core.TaskRef{Tracker: "tasks", ID: "T-1"}}}
	st.mu.Unlock()

	// Backoff is 60s (2 * 30s); durable event must wake well within 2s.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st.mu.Lock()
		got := st.getCalls
		st.mu.Unlock()
		if got > before {
			stop()
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	stop()
	t.Fatalf("durable event did not bypass 60s reconcile backoff within 2s (getCalls stayed %d)", before)
}
