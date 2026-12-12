package orchestratorkit

import (
	"context"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// pendingJournal is a DeliveryJournal that holds accepted events until they are completed.
type pendingJournal struct {
	mu      sync.Mutex
	events  []core.Delivery
	settled map[string]bool
}

func (j *pendingJournal) AcceptEvent(_ context.Context, d core.Delivery) (bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, d)
	return true, nil
}

func (j *pendingJournal) CompleteEvent(_ context.Context, key string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.settled == nil {
		j.settled = map[string]bool{}
	}
	j.settled[key] = true
	return nil
}

func (j *pendingJournal) PendingEvents(context.Context) ([]core.Delivery, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []core.Delivery
	for _, d := range j.events {
		if !j.settled[d.Event.Key] {
			out = append(out, d)
		}
	}
	return out, nil
}

func (j *pendingJournal) FailEvent(context.Context, string, string, int) (bool, error) {
	return false, nil
}
func (j *pendingJournal) EffectApplied(context.Context, string, string) (bool, error) {
	return false, nil
}
func (j *pendingJournal) MarkEffectApplied(context.Context, string, string) error { return nil }
func (j *pendingJournal) Decision(context.Context, string, string) ([]core.Effect, bool, error) {
	return nil, false, nil
}
func (j *pendingJournal) StoreDecision(context.Context, string, string, []core.Effect) error {
	return nil
}
func (j *pendingJournal) Durable() bool { return true }
func (j *pendingJournal) Close() error  { return nil }

// A tick with a due run.start that did not launch leaves its delivery pending; a tick that decided
// nothing more settles it.
func TestWaveTrackerReleasesADeliveryWhoseStartDidNotLaunch(t *testing.T) {
	for _, tc := range []struct {
		name         string
		startsLeft   bool
		wantComplete bool
	}{
		{"a start left", true, false},
		{"no start left", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			j := &pendingJournal{}
			d := &driver{dl: core.NewDeliveries(j)}
			dl := core.Delivery{Event: core.Event{Key: "wake-1", Kind: core.EventManual}}
			if fresh, err := d.dl.Accept(ctx, dl); err != nil || !fresh {
				t.Fatalf("Accept = %v, %v", fresh, err)
			}
			wt := newWaveTracker(d)
			wt.recordTick(ctx, dl.Event.Key, nil, tc.startsLeft, nil)
			wt.settleAll(ctx)

			if got := j.settled[dl.Event.Key]; got != tc.wantComplete {
				t.Fatalf("delivery completed = %v, want %v", got, tc.wantComplete)
			}
			recovered, err := d.dl.Recover(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(recovered) == 1; got != !tc.wantComplete {
				t.Fatalf("recovered = %+v; a released delivery must come back, a settled one must not", recovered)
			}
		})
	}
}

func TestNullResultKeepsATickThatCollectedStarts(t *testing.T) {
	start := core.Effect{Key: "start:dev", Kind: core.EffectRunStart, Args: map[string]any{"node": "dev"}}
	for _, tc := range []struct {
		name string
		pr   *core.ProcessResult
		want bool
	}{
		{"nil result", nil, true},
		{"no tick", &core.ProcessResult{}, true},
		{"empty tick", &core.ProcessResult{Tick: &core.TickResult{}}, true},
		{"starts with no effects", &core.ProcessResult{Tick: &core.TickResult{}, Starts: []core.Effect{start}}, false},
		{"effects", &core.ProcessResult{Tick: &core.TickResult{Effects: []core.Effect{start}}}, false},
	} {
		if got := nullResult(tc.pr); got != tc.want {
			t.Errorf("%s: nullResult = %v, want %v", tc.name, got, tc.want)
		}
	}
}
