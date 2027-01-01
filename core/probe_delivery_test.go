package core_test

import (
	"context"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// What a probe decided survives a stop between two of its effects; else it leaves nothing in the journal.
func TestProbeDecisionIsResumed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, fail string
		pending    int
	}{{"no failure", "", 0}, {"the first effect fails", effCommentPut, 0}, {"the second effect fails", effLabelSet, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			eng, tr := twoEffectEngine(t, map[string]int{tc.fail: 1})
			j := newMemJournal()
			probe := manualDelivery("probe").Event
			if _, err := core.NewDeliveries(j).ProcessProbe(ctx, eng, probe, core.ProcessOpts{}); (err != nil) != (tc.fail != "") {
				t.Fatal(err)
			}
			// A new process finds only the journal, and resumes the probe before it does anything else.
			q := core.NewDeliveries(j)
			other := manualDelivery("older")
			j.events["older"], j.order = &memEvent{d: other, state: "pending"}, append([]string{"older"}, j.order...)
			pending, err := q.Recover(ctx)
			if n := len(pending) - 1; n >= 0 && pending[n].Event.Key == "older" {
				pending = pending[:n]
			}
			delete(j.events, "older")
			if err != nil || len(pending) != tc.pending || len(j.events) != tc.pending {
				t.Fatalf("pending %+v, journal %v, %v", pending, j.events, err)
			}
			for _, d := range pending {
				if _, err := q.Process(ctx, eng, d, core.ProcessOpts{}); err != nil {
					t.Fatal(err)
				}
				if tr.count[effCommentPut] != 1 || tr.count[effLabelSet] != 1 {
					t.Fatalf("counts %v, want each effect once", tr.count)
				}
			}
		})
	}
}
