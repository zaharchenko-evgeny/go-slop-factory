package processkit

import (
	"context"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestParseDateAndMinutes(t *testing.T) {
	for text, want := range map[string]string{"2026-12-01": "2026-12-01T00:00:00Z", " 2026-12-01T09:30 ": "2026-12-01T09:30:00Z", "2026-12-01T09:30:05": "2026-12-01T09:30:05Z", "2026-12-01T09:30:00+02:00": "2026-12-01T07:30:00Z"} {
		if at, err := ParseDate(text); err != nil || at.UTC().Format(time.RFC3339) != want {
			t.Errorf("%q is %v, %v, want %s", text, at, err, want)
		}
	}
	if _, err := ParseDate("tomorrow"); err == nil {
		t.Error("tomorrow is no date")
	}
	if m, err := ParseMinutes("P1DT30M"); err != nil || m != 24*60+30 {
		t.Errorf("%v, %v", m, err)
	}
	for _, text := range []string{"PT20S", "1h", ""} {
		if _, err := ParseMinutes(text); err == nil {
			t.Errorf("%q must not parse", text)
		}
	}
}

type recorder struct {
	now  time.Time
	sent []core.Effect
}

func (r *recorder) DispatchEffect(_ context.Context, eff core.Effect) error {
	r.sent = append(r.sent, eff)
	return nil
}
func (*recorder) HasHandler(string) bool              { return true }
func (*recorder) Tracker(string) (core.Tracker, bool) { return nil, false }
func (*recorder) FactoryOwner() string                { return "" }
func (r *recorder) Now() time.Time                    { return r.now }

// A factory that was down for three rounds reminds once, not three times.
func TestCountEventSkipsMissedRounds(t *testing.T) {
	since := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		after        time.Duration
		round, every string
		want         int
	}{
		"first":           {61 * time.Minute, "", "60", 1},
		"second":          {125 * time.Minute, "1", "60", 2},
		"after a pause":   {250 * time.Minute, "1", "60", 4},
		"not a timer":     {250 * time.Minute, "1", "", 2},
		"a little early ": {59 * time.Minute, "", "60", 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := &recorder{now: since.Add(c.after)}
			eff := core.Effect{Kind: EffectEventFired, Args: map[string]any{"event": "nag-owner", "since": since.Format(time.RFC3339Nano), "round": c.round, "every": c.every}}
			if err := (handler{}).countEvent(t.Context(), r, eff); err != nil || len(r.sent) != 1 {
				t.Fatalf("%v, %v", r.sent, err)
			}
			value, _ := r.sent[0].Args["value"].(map[string]any)
			if r.sent[0].Args["key"] != "fired_nag_owner" || value["round"] != c.want {
				t.Errorf("stored %v, want round %d", r.sent[0].Args, c.want)
			}
		})
	}
}
