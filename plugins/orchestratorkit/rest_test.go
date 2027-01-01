package orchestratorkit

import (
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestRestEnds(t *testing.T) {
	now := time.Now()
	ref, on := core.TaskRef{Tracker: "gh", ID: "1"}, core.TaskRef{Tracker: "gh", ID: "2"}
	for name, tc := range map[string]struct {
		change func(*rest, *loop)
		want   bool
	}{
		"nothing changed":               {func(*rest, *loop) {}, true},
		"never driven to the end":       {func(r *rest, _ *loop) { r.watched = false }, false},
		"the full check is due":         {func(r *rest, _ *loop) { r.at = now.Add(-fullCheckInterval) }, false},
		"another decision is due":       {func(r *rest, _ *loop) { r.due = "stage.set" }, false},
		"the dependency is not polled":  {func(_ *rest, l *loop) { l.polled = nil }, false},
		"the dependency changed since":  {func(r *rest, l *loop) { l.changedAt[on] = r.at }, false},
		"it was read too soon after":    {func(r *rest, l *loop) { l.changedAt[ref] = r.at.Add(-time.Second) }, false},
		"the dependency changed before": {func(r *rest, l *loop) { l.changedAt[on] = r.at.Add(-settleTime) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			d := &driver{cw: &core.CompiledWorkflow{}}
			l := &loop{d: d, pollInterval: time.Minute, polled: map[core.TaskRef]bool{on: true}, changedAt: map[core.TaskRef]time.Time{}}
			r := rest{env: "main", ref: ref, at: now.Add(-time.Minute), on: []core.TaskRef{on}, watched: true}
			tc.change(&r, l)
			d.rests.set(r)
			if got := l.resting("main", ref, now); got != tc.want {
				t.Errorf("resting = %v, want %v", got, tc.want)
			}
		})
	}
}
