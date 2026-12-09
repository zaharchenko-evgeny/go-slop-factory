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
