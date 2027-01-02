package kittest

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// createCases runs the CreateTask conformance cases, each on a fresh harness.
func createCases(t *testing.T, newOne func(*testing.T) Harness, opts Options) {
	splitCase(t, newOne, opts)
	ctx := context.Background()
	t.Run("create task picks unused id and stores stage, labels, fields", func(t *testing.T) {
		h := newOne(t)
		c, ok := h.Tracker.(core.TaskCreator)
		if !ok {
			t.Fatal("tracker does not implement core.TaskCreator")
		}
		if _, err := c.CreateTask(ctx, core.NewTaskSpec{Body: "no title"}); err == nil {
			t.Fatal("expected error for empty title")
		}
		fields := map[string]string{"Subsystem": "Harbor"}
		ref, err := c.CreateTask(ctx, core.NewTaskSpec{Title: "New", Body: "body", Stage: "in-progress", Labels: []string{"bug"}, Fields: fields})
		if err != nil {
			t.Fatal(err)
		}
		fields["Subsystem"] = "mutated"
		if ref.Tracker != opts.TrackerName || (!opts.GeneratedIDs && ref.ID != opts.SecondTaskID) || ref.ID == "" || ref.ID == opts.TaskID {
			t.Fatalf("ref = %+v", ref)
		}
		f := readFacts(t, h, ref.ID)
		if f.Title != "New" || trackerkit.Body(f) != "body" || f.Stage != "in-progress" || f.Closed || f.Fields["Subsystem"] != "Harbor" {
			t.Fatalf("facts: %+v", f)
		}
		if !opts.NoStateMirror && trackerkit.State(f) != "In Progress" {
			t.Fatalf("state = %q", trackerkit.State(f))
		}
		if !opts.NoHistory && (f.StageSince.IsZero() || len(trackerkit.History(f)) != 1 || f.StageAttempts != 1) {
			t.Fatalf("history facts: %+v", f)
		}
		if !opts.IgnoreExtraLabels && !reflect.DeepEqual(trackerkit.Labels(f), []string{"bug"}) {
			t.Fatalf("labels = %v", trackerkit.Labels(f))
		} else if opts.IgnoreExtraLabels && !slices.Contains(trackerkit.Labels(f), "bug") {
			t.Fatalf("labels = %v, missing bug", trackerkit.Labels(f))
		}
		refs, err := h.Tracker.ListActive(ctx, map[string]string{"Subsystem": "Harbor"})
		if err != nil {
			t.Fatal(err)
		}
		if len(refs) != 2 || refs[1].ID != ref.ID {
			t.Fatalf("active = %v", refs)
		}
		ref2, err := c.CreateTask(ctx, core.NewTaskSpec{Title: "No stage"})
		if err != nil || ref2.ID == "" || (!opts.GeneratedIDs && ref2.ID != "T-3") || ref2.ID == ref.ID {
			t.Fatalf("ref = %+v err %v", ref2, err)
		}
		if f = readFacts(t, h, ref2.ID); f.Stage != "" || f.Fields == nil {
			t.Fatalf("facts: %+v", f)
		}
		if !opts.NoHistory && len(trackerkit.History(f)) != 0 {
			t.Fatalf("history: %+v", trackerkit.History(f))
		}
	})

	keyCase(t, newOne)
	blockedCase(t, newOne, opts)
}

func blockedCase(t *testing.T, newOne func(*testing.T) Harness, opts Options) {
	ctx := context.Background()
	t.Run("create task with blocked_by keeps the edge open until the blocker closes", func(t *testing.T) {
		h := newOne(t)
		c, ok := h.Tracker.(core.TaskCreator)
		if !ok {
			t.Fatal("tracker does not implement core.TaskCreator")
		}
		ref, err := c.CreateTask(ctx, core.NewTaskSpec{Title: "Dependent", BlockedBy: []string{opts.TaskID}})
		if err != nil {
			t.Fatal(err)
		}
		if ti(readFacts(t, h, ref.ID)).BlockersClosed {
			t.Fatalf("blocker %s is open, so blockers_closed must be false", opts.TaskID)
		}
		if got := ti(readFacts(t, h, ref.ID)).Blockers; !slices.Equal(got, []string{opts.TaskID}) {
			t.Fatalf("blockers = %v, want [%s]", got, opts.TaskID)
		}
		applyEffect(t, h, core.Effect{Key: "done", Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", Tracker: opts.TrackerName, ID: opts.TaskID}, Args: map[string]any{"value": "done"}})
		if !ti(readFacts(t, h, ref.ID)).BlockersClosed {
			t.Fatal("blockers_closed must become true once the blocker closes")
		}
	})
}

func splitCase(t *testing.T, newOne func(*testing.T) Harness, opts Options) {
	ctx := context.Background()
	t.Run("issue.create starts the children in a stage and keeps their order", func(t *testing.T) {
		h := newOne(t)
		split := func(children ...any) core.Effect {
			return core.Effect{Key: "split", Kind: trackerkit.EffectIssueCreate, Target: core.Ref{Kind: "task", Tracker: opts.TrackerName, ID: opts.TaskID},
				Args: map[string]any{"stage": "in-progress", "children": children}}
		}
		first := map[string]any{"title": "First part", "body": "a"}
		second := map[string]any{"title": "Second part", "after": []any{"First part"}}
		for name, children := range map[string][]any{"unknown": {second}, "later": {second, first}, "no title": {first, map[string]any{"body": "b"}}, "same title": {first, first}, "none": {}} {
			if err := h.Tracker.Apply(ctx, split(children...)); err == nil {
				t.Errorf("%s: a wrong list was accepted", name)
			}
		}
		applyEffect(t, h, split(first, second))
		applyEffect(t, h, split(first, second))
		kids := ti(readFacts(t, h, opts.TaskID)).Children
		if len(kids) != 2 {
			t.Fatalf("children = %v, want the two of the right list, once", kids)
		}
		a, b := readFacts(t, h, kids[0]), readFacts(t, h, kids[1])
		if a.Title != "First part" || a.Stage != "in-progress" || !ti(a).BlockersClosed || b.Stage != "in-progress" || !slices.Equal(ti(b).Blockers, kids[:1]) || ti(b).BlockersClosed {
			t.Fatalf("children: %+v\n%+v", a, b)
		}
	})
}

func keyCase(t *testing.T, newOne func(*testing.T) Harness) {
	ctx := context.Background()
	t.Run("create task with a key twice returns the same task, even after it closed", func(t *testing.T) {
		h := newOne(t)
		c, ok := h.Tracker.(core.TaskCreator)
		if !ok {
			t.Fatal("tracker does not implement core.TaskCreator")
		}
		first, err := c.CreateTask(ctx, core.NewTaskSpec{Title: "Mail", Stage: "in-progress", Key: "mail-1"})
		if err != nil {
			t.Fatal(err)
		}
		applyEffect(t, h, core.Effect{Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", Tracker: first.Tracker, ID: first.ID}, Args: map[string]any{"value": "done"}})
		if again, err := c.CreateTask(ctx, core.NewTaskSpec{Title: "Mail", Stage: "in-progress", Key: "mail-1"}); err != nil || again != first {
			t.Fatalf("same key: ref = %+v, %v, want %+v", again, err, first)
		}
		if other, err := c.CreateTask(ctx, core.NewTaskSpec{Title: "Mail", Stage: "in-progress", Key: "mail-2"}); err != nil || other == first {
			t.Fatalf("another key: ref = %+v, %v", other, err)
		}
	})
}

func readFacts(t *testing.T, h Harness, id string) core.TaskFacts {
	t.Helper()
	f, err := h.Tracker.ReadTask(context.Background(), core.TaskRef{Tracker: h.Tracker.Name(), ID: id})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func applyEffect(t *testing.T, h Harness, e core.Effect) {
	t.Helper()
	if err := h.Tracker.Apply(context.Background(), e); err != nil {
		t.Fatalf("apply %s: %v", e.Kind, err)
	}
}
