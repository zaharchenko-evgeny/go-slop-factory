// Package kittest is a behaviour suite every Store-backed local tracker must pass.
package kittest

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// Harness gives the suite a tracker plus direct access to its storage.
type Harness struct {
	Tracker core.Tracker
	Put     func(*trackerkit.Task)
	Edit    func(id string, fn func(*trackerkit.Task))
}

// Config is the tracker config the suite expects the harness to be built with.
func Config() trackerkit.Config {
	return trackerkit.Config{
		DoneState:    "Done",
		StateMirror:  map[string]string{"in-progress": "In Progress", "done": "Done"},
		ScopedPrefix: []string{"risk:", "complexity:", "tier:"},
	}
}

func ti(f core.TaskFacts) trackerkit.TaskInfo { return trackerkit.ReadTaskData(f) }

func eff(kind, id string, args map[string]any) core.Effect {
	return core.Effect{Key: kind + id, Kind: kind, Target: core.Ref{Kind: "task", Tracker: "t", ID: id}, Args: args}
}

// Run executes the suite; newHarness must return a fresh empty tracker built from Config().
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	ctx := context.Background()
	apply := func(t *testing.T, h Harness, e core.Effect) {
		t.Helper()
		if err := h.Tracker.Apply(ctx, e); err != nil {
			t.Fatalf("apply %s: %v", e.Kind, err)
		}
	}
	read := func(t *testing.T, h Harness, id string) core.TaskFacts {
		t.Helper()
		f, err := h.Tracker.ReadTask(ctx, core.TaskRef{Tracker: "t", ID: id})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	newOne := func(t *testing.T) Harness {
		h := newHarness(t)
		if err := h.Tracker.EnsureStages(ctx, []string{"todo", "done"}); err != nil {
			t.Fatal(err)
		}
		h.Put(&trackerkit.Task{ID: "T-1", Title: "First", Body: "do it", Stage: "todo", Fields: map[string]string{"Subsystem": "Harbor"}})
		return h
	}

	t.Run("read task and unknown", func(t *testing.T) {
		h := newOne(t)
		f := read(t, h, "T-1")
		if f.Title != "First" || trackerkit.Body(f) != "do it" || f.Stage != "todo" || f.Tracker != "t" || !ti(f).BlockersClosed || !ti(f).ChildrenClosed {
			t.Fatalf("facts: %+v", f)
		}
		if _, err := h.Tracker.ReadTask(ctx, core.TaskRef{ID: "nope"}); err == nil {
			t.Fatal("expected error for missing task")
		}
	})

	t.Run("stage.set mirrors state, tracks history and closes", func(t *testing.T) {
		h := newOne(t)
		apply(t, h, eff(core.EffectStageSet, "T-1", map[string]any{"value": "in-progress"}))
		f := read(t, h, "T-1")
		if f.Stage != "in-progress" || trackerkit.State(f) != "In Progress" || f.Closed || f.StageAttempts != 1 || len(trackerkit.History(f)) != 1 || f.StageSince.IsZero() {
			t.Fatalf("after in-progress: %+v", f)
		}
		apply(t, h, eff(core.EffectStageSet, "T-1", map[string]any{"value": "in-progress"}))
		if f = read(t, h, "T-1"); len(trackerkit.History(f)) != 1 {
			t.Fatalf("repeat stage.set must be idempotent: %+v", trackerkit.History(f))
		}
		apply(t, h, eff(core.EffectStageSet, "T-1", map[string]any{"value": "todo"}))
		apply(t, h, eff(core.EffectStageSet, "T-1", map[string]any{"value": "in-progress"}))
		if f = read(t, h, "T-1"); f.StageAttempts != 2 {
			t.Fatalf("attempts = %d, want 2", f.StageAttempts)
		}
		apply(t, h, eff(core.EffectStageSet, "T-1", map[string]any{"value": "done"}))
		f = read(t, h, "T-1")
		if !f.Closed || trackerkit.State(f) != "Done" {
			t.Fatalf("done: %+v", f)
		}
		refs, _ := h.Tracker.ListActive(ctx, nil)
		if len(refs) != 0 {
			t.Fatalf("closed task listed: %v", refs)
		}
	})

	t.Run("scoped labels replace and unset", func(t *testing.T) {
		h := newOne(t)
		for _, l := range []string{"risk:low", "bug", "risk:high", "tier:1"} {
			apply(t, h, eff(trackerkit.EffectLabelSet, "T-1", map[string]any{"value": l}))
		}
		if got := trackerkit.Labels(read(t, h, "T-1")); !reflect.DeepEqual(got, []string{"bug", "risk:high", "tier:1"}) {
			t.Fatalf("labels = %v", got)
		}
		apply(t, h, eff(trackerkit.EffectLabelUnset, "T-1", map[string]any{"value": "bug"}))
		if got := trackerkit.Labels(read(t, h, "T-1")); !reflect.DeepEqual(got, []string{"risk:high", "tier:1"}) {
			t.Fatalf("labels = %v", got)
		}
	})

	t.Run("field.set direct and size bucket", func(t *testing.T) {
		h := newOne(t)
		apply(t, h, eff(trackerkit.EffectFieldSet, "T-1", map[string]any{"name": "Area", "value": "core"}))
		sizes := map[string]any{"XS": 50, "S": 150, "M": 400}
		cases := map[int]string{10: "XS", 50: "XS", 51: "S", 400: "M", 9000: "M"}
		for n, want := range cases {
			apply(t, h, eff(trackerkit.EffectFieldSet, "T-1", map[string]any{"name": "Effort", "from": n, "sizes": sizes}))
			if got := read(t, h, "T-1").Fields["Effort"]; got != want {
				t.Fatalf("size %d -> %q, want %q", n, got, want)
			}
		}
		f := read(t, h, "T-1")
		if f.Fields["Area"] != "core" || f.Fields["Subsystem"] != "Harbor" {
			t.Fatalf("fields = %v", f.Fields)
		}
	})

	t.Run("comments put upsert and human reply detection", func(t *testing.T) {
		h := newOne(t)
		apply(t, h, eff(trackerkit.EffectCommentPut, "T-1", map[string]any{"body": "hello"}))
		apply(t, h, eff(trackerkit.EffectCommentUpsert, "T-1", map[string]any{"slot": "plan", "body": "v1"}))
		apply(t, h, eff(trackerkit.EffectCommentUpsert, "T-1", map[string]any{"slot": "plan", "body": "v2"}))
		f := read(t, h, "T-1")
		if len(trackerkit.Comments(f)) != 2 || trackerkit.Comments(f)[1].Body != "v2" || trackerkit.Comments(f)[1].Slot != "plan" || !trackerkit.Comments(f)[0].IsBot {
			t.Fatalf("comments: %+v", trackerkit.Comments(f))
		}
		if ti(f).LastHumanCommentAfterBot {
			t.Fatal("no human comment yet")
		}
		h.Edit("T-1", func(tk *trackerkit.Task) {
			tk.Comments = append(tk.Comments, trackerkit.Comment{ID: "h1", Author: "alice", Body: "thanks", CreatedAt: time.Now().UTC()})
		})
		if !ti(read(t, h, "T-1")).LastHumanCommentAfterBot {
			t.Fatal("expected human comment after bot")
		}
		apply(t, h, eff(trackerkit.EffectCommentPut, "T-1", map[string]any{"body": "reply"}))
		if ti(read(t, h, "T-1")).LastHumanCommentAfterBot {
			t.Fatal("bot replied; flag must clear")
		}
	})

	t.Run("assign", func(t *testing.T) {
		h := newOne(t)
		apply(t, h, eff(trackerkit.EffectAssign, "T-1", map[string]any{"value": "bob"}))
		if got := trackerkit.Assignee(read(t, h, "T-1")); got != "bob" {
			t.Fatalf("assignee %q", got)
		}
	})

	t.Run("issue.create links children and ChildrenClosed follows them", func(t *testing.T) {
		h := newOne(t)
		args := map[string]any{"children": []any{
			map[string]any{"title": "Part A", "body": "a", "labels": []any{"x"}},
			map[string]any{"title": "Part B", "fields": map[string]any{"Area": "ui"}},
		}}
		apply(t, h, eff(trackerkit.EffectIssueCreate, "T-1", args))
		apply(t, h, eff(trackerkit.EffectIssueCreate, "T-1", args)) // idempotent retry
		refs, _ := h.Tracker.ListActive(ctx, map[string]string{"Subsystem": "Harbor"})
		if len(refs) != 3 {
			t.Fatalf("active = %v, want parent + 2 children inheriting scope", refs)
		}
		if ti(read(t, h, "T-1")).ChildrenClosed {
			t.Fatal("children open")
		}
		for _, r := range refs {
			if r.ID != "T-1" {
				apply(t, h, eff(core.EffectStageSet, r.ID, map[string]any{"value": "done"}))
			}
		}
		if !ti(read(t, h, "T-1")).ChildrenClosed {
			t.Fatal("children closed")
		}
	})

	t.Run("lesson.record and blocker.park", func(t *testing.T) {
		h := newOne(t)
		l := map[string]any{"scope": "project", "target": "AGENTS.md", "text": "run tests first"}
		apply(t, h, eff(trackerkit.EffectLessonRecord, "T-1", l))
		apply(t, h, eff(trackerkit.EffectLessonRecord, "T-1", l))
		f := read(t, h, "T-1")
		if !trackerkit.HasLabel(f, "factory:lesson") || len(trackerkit.Comments(f)) != 1 {
			t.Fatalf("lesson: %+v", f)
		}
		apply(t, h, eff(trackerkit.EffectBlockerPark, "T-1", map[string]any{"title": "Need creds", "reason": "no token"}))
		f = read(t, h, "T-1")
		if !trackerkit.HasLabel(f, "factory:blocked") || ti(f).BlockersClosed {
			t.Fatalf("blocked: %+v", f)
		}
		refs, _ := h.Tracker.ListActive(ctx, nil)
		for _, r := range refs {
			if r.ID != "T-1" {
				apply(t, h, eff(core.EffectStageSet, r.ID, map[string]any{"value": "done"}))
			}
		}
		if !ti(read(t, h, "T-1")).BlockersClosed {
			t.Fatal("blocker closed")
		}
	})

	t.Run("unsupported effect and missing target error", func(t *testing.T) {
		h := newOne(t)
		if err := h.Tracker.Apply(ctx, eff("bogus", "T-1", nil)); err == nil {
			t.Fatal("want error")
		}
		if err := h.Tracker.Apply(ctx, eff(trackerkit.EffectAssign, "zzz", map[string]any{"value": "x"})); err == nil {
			t.Fatal("want error")
		}
	})

	t.Run("poll emits stage and human comment events since", func(t *testing.T) {
		h := newOne(t)
		before := time.Now().UTC().Add(-time.Second)
		apply(t, h, eff(core.EffectStageSet, "T-1", map[string]any{"value": "in-progress"}))
		h.Edit("T-1", func(tk *trackerkit.Task) {
			tk.Comments = append(tk.Comments, trackerkit.Comment{ID: "h1", Author: "alice", Body: "hi", CreatedAt: time.Now().UTC()})
			tk.UpdatedAt = time.Now().UTC()
		})
		evs, err := h.Tracker.Poll(ctx, map[string]string{"Subsystem": "Harbor"}, before)
		if err != nil {
			t.Fatal(err)
		}
		kinds := map[string]int{}
		for _, e := range evs {
			kinds[e.Kind]++
			if e.Task.ID != "T-1" || e.Key == "" {
				t.Fatalf("bad event %+v", e)
			}
		}
		if kinds[core.EventStageChanged] != 1 || kinds[trackerkit.EventHumanComment] != 1 {
			t.Fatalf("events: %v", kinds)
		}
		if evs, _ := h.Tracker.Poll(ctx, nil, time.Now().UTC().Add(time.Hour)); len(evs) != 0 {
			t.Fatalf("future since: %v", evs)
		}
		if evs, _ := h.Tracker.Poll(ctx, map[string]string{"Subsystem": "Other"}, before); len(evs) != 0 {
			t.Fatalf("scope mismatch: %v", evs)
		}
	})

	t.Run("list active filters by scope", func(t *testing.T) {
		h := newOne(t)
		h.Put(&trackerkit.Task{ID: "T-2", Title: "Other", Fields: map[string]string{"Subsystem": "Other"}})
		refs, _ := h.Tracker.ListActive(ctx, map[string]string{"Subsystem": "Harbor"})
		if len(refs) != 1 || refs[0].ID != "T-1" {
			t.Fatalf("refs = %v", refs)
		}
		if refs, _ = h.Tracker.ListActive(ctx, nil); len(refs) != 2 {
			t.Fatalf("refs = %v", refs)
		}
	})

	t.Run("concurrent applies are race free", func(t *testing.T) {
		h := newOne(t)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = h.Tracker.Apply(ctx, eff(trackerkit.EffectCommentPut, "T-1", map[string]any{"body": "x"}))
			}()
		}
		wg.Wait()
		if n := len(trackerkit.Comments(read(t, h, "T-1"))); n != 8 {
			t.Fatalf("comments = %d", n)
		}
	})

	t.Run("concurrent reads, lists, polls and applies lose no update", func(t *testing.T) {
		h := newOne(t)
		h.Put(&trackerkit.Task{ID: "T-2", Title: "Second", Stage: "todo", Fields: map[string]string{"Subsystem": "Harbor"}})
		const n = 8
		since := time.Now().UTC().Add(-time.Hour)
		errs := make(chan error, 6*n)
		var wg sync.WaitGroup
		run := func(fn func() error) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- fn()
			}()
		}
		for i := 0; i < n; i++ {
			label := "l" + string(rune('a'+i))
			run(func() error {
				return h.Tracker.Apply(ctx, eff(trackerkit.EffectLabelSet, "T-1", map[string]any{"value": label}))
			})
			run(func() error {
				return h.Tracker.Apply(ctx, eff(trackerkit.EffectCommentPut, "T-1", map[string]any{"body": label}))
			})
			run(func() error {
				return h.Tracker.Apply(ctx, eff(trackerkit.EffectLabelSet, "T-2", map[string]any{"value": label}))
			})
			run(func() error {
				_, err := h.Tracker.ReadTask(ctx, core.TaskRef{Tracker: "t", ID: "T-1"})
				return err
			})
			run(func() error {
				_, err := h.Tracker.ListActive(ctx, map[string]string{"Subsystem": "Harbor"})
				return err
			})
			run(func() error {
				_, err := h.Tracker.Poll(ctx, nil, since)
				return err
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range []string{"T-1", "T-2"} {
			if got := trackerkit.Labels(read(t, h, id)); len(got) != n {
				t.Fatalf("%s labels = %v, want %d", id, got, n)
			}
		}
		if got := trackerkit.Comments(read(t, h, "T-1")); len(got) != n {
			t.Fatalf("comments = %d, want %d", len(got), n)
		}
	})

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
		if ref.ID != "T-2" || ref.Tracker != "t" {
			t.Fatalf("ref = %+v, want t/T-2", ref)
		}
		f := read(t, h, ref.ID)
		if f.Title != "New" || trackerkit.Body(f) != "body" || f.Stage != "in-progress" || trackerkit.State(f) != "In Progress" || f.Closed ||
			f.StageSince.IsZero() || len(trackerkit.History(f)) != 1 || f.StageAttempts != 1 ||
			!reflect.DeepEqual(trackerkit.Labels(f), []string{"bug"}) || f.Fields["Subsystem"] != "Harbor" {
			t.Fatalf("facts: %+v", f)
		}
		refs, _ := h.Tracker.ListActive(ctx, map[string]string{"Subsystem": "Harbor"})
		if len(refs) != 2 || refs[1].ID != "T-2" {
			t.Fatalf("active = %v", refs)
		}
		ref, err = c.CreateTask(ctx, core.NewTaskSpec{Title: "No stage"})
		if err != nil || ref.ID != "T-3" {
			t.Fatalf("ref = %+v err %v", ref, err)
		}
		if f = read(t, h, ref.ID); f.Stage != "" || len(trackerkit.History(f)) != 0 || f.Fields == nil {
			t.Fatalf("facts: %+v", f)
		}
	})
}
