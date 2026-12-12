// Package kittest is a behaviour suite every Store-backed local tracker must pass.
package kittest

import (
	"context"
	"reflect"
	"slices"
	"strings"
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
	// StageLess returns the ids of the issues ListActive hides because they carry no
	// stage tag (issue.create children, blocker.park blockers). Leave nil when the
	// tracker lists them.
	StageLess func() []string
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

// Options customizes trackerkit/kittest assertions for trackers whose backing
// store differs from local markdown/sqlite (e.g. remote REST APIs).
type Options struct {
	TrackerName       string           // default "t"
	TaskID            string           // default "T-1"
	SecondTaskID      string           // default "T-2"
	NoHistory         bool             // remote trackers without persisted stage history / attempts / stage_since
	NoStateMirror     bool             // e.g. GitHub Issues has open/closed only, no custom State string
	IgnoreExtraLabels bool             // tracker stores stage/fields inside labels alongside free-form labels
	MarkerInBody      bool             // comments include <!-- factory:... --> marker suffix in body
	GeneratedIDs      bool             // tracker generates non-T-2/T-3 IDs in CreateTask
	Now               func() time.Time // clock base for Poll (defaults to time.Now().UTC())
}

// Run executes the suite; newHarness must return a fresh empty tracker built from Config().
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	RunWithOptions(t, Options{}, newHarness)
}

// RunWithOptions executes the suite with tracker-specific capability options.
func RunWithOptions(t *testing.T, opts Options, newHarness func(t *testing.T) Harness) {
	if opts.TrackerName == "" {
		opts.TrackerName = "t"
	}
	if opts.TaskID == "" {
		opts.TaskID = "T-1"
	}
	if opts.SecondTaskID == "" {
		opts.SecondTaskID = "T-2"
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	eff := func(kind, id string, args map[string]any) core.Effect {
		return core.Effect{Key: kind + id, Kind: kind, Target: core.Ref{Kind: "task", Tracker: opts.TrackerName, ID: id}, Args: args}
	}
	hasBody := func(got, want string) bool {
		if opts.MarkerInBody {
			return strings.HasPrefix(got, want)
		}
		return got == want
	}
	ctx := context.Background()
	apply := func(t *testing.T, h Harness, e core.Effect) {
		t.Helper()
		if err := h.Tracker.Apply(ctx, e); err != nil {
			t.Fatalf("apply %s: %v", e.Kind, err)
		}
	}
	read := func(t *testing.T, h Harness, id string) core.TaskFacts {
		t.Helper()
		f, err := h.Tracker.ReadTask(ctx, core.TaskRef{Tracker: opts.TrackerName, ID: id})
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
		h.Put(&trackerkit.Task{ID: opts.TaskID, Title: "First", Body: "do it", Stage: "todo", Fields: map[string]string{"Subsystem": "Harbor"}})
		return h
	}
	// others names the issues a task created besides itself. A tracker that filters
	// ListActive on the stage tag reports them through Harness.StageLess instead.
	others := func(h Harness, parent string, refs []core.TaskRef) []string {
		if h.StageLess != nil {
			return h.StageLess()
		}
		var out []string
		for _, r := range refs {
			if r.ID != parent {
				out = append(out, r.ID)
			}
		}
		return out
	}

	t.Run("read task and unknown", func(t *testing.T) {
		h := newOne(t)
		f := read(t, h, opts.TaskID)
		if f.Title != "First" || trackerkit.Body(f) != "do it" || f.Stage != "todo" || f.Tracker != opts.TrackerName || !ti(f).BlockersClosed || !ti(f).ChildrenClosed {
			t.Fatalf("facts: %+v", f)
		}
		if _, err := h.Tracker.ReadTask(ctx, core.TaskRef{ID: "nope"}); err == nil {
			t.Fatal("expected error for missing task")
		}
	})

	t.Run("stage.set mirrors state, tracks history and closes", func(t *testing.T) {
		h := newOne(t)
		apply(t, h, eff(core.EffectStageSet, opts.TaskID, map[string]any{"value": "in-progress"}))
		f := read(t, h, opts.TaskID)
		if f.Stage != "in-progress" || f.Closed {
			t.Fatalf("after in-progress: %+v", f)
		}
		if !opts.NoStateMirror && trackerkit.State(f) != "In Progress" {
			t.Fatalf("state = %q, want In Progress", trackerkit.State(f))
		}
		if !opts.NoHistory && (f.StageAttempts != 1 || len(trackerkit.History(f)) != 1 || f.StageSince.IsZero()) {
			t.Fatalf("history after in-progress: %+v", f)
		}
		apply(t, h, eff(core.EffectStageSet, opts.TaskID, map[string]any{"value": "in-progress"}))
		if !opts.NoHistory {
			if f = read(t, h, opts.TaskID); len(trackerkit.History(f)) != 1 {
				t.Fatalf("repeat stage.set must be idempotent: %+v", trackerkit.History(f))
			}
		}
		apply(t, h, eff(core.EffectStageSet, opts.TaskID, map[string]any{"value": "todo"}))
		apply(t, h, eff(core.EffectStageSet, opts.TaskID, map[string]any{"value": "in-progress"}))
		if !opts.NoHistory {
			if f = read(t, h, opts.TaskID); f.StageAttempts != 2 {
				t.Fatalf("attempts = %d, want 2", f.StageAttempts)
			}
		}
		apply(t, h, eff(core.EffectStageSet, opts.TaskID, map[string]any{"value": "done"}))
		f = read(t, h, opts.TaskID)
		if !f.Closed {
			t.Fatalf("done closed=false: %+v", f)
		}
		if !opts.NoStateMirror && trackerkit.State(f) != "Done" {
			t.Fatalf("done state = %q, want Done", trackerkit.State(f))
		}
		refs, err := h.Tracker.ListActive(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range refs {
			if r.ID == opts.TaskID {
				t.Fatalf("closed task listed: %v", refs)
			}
		}
	})

	t.Run("scoped labels replace and unset", func(t *testing.T) {
		h := newOne(t)
		for _, l := range []string{"risk:low", "bug", "risk:high", "tier:1"} {
			apply(t, h, eff(trackerkit.EffectLabelSet, opts.TaskID, map[string]any{"value": l}))
		}
		got := trackerkit.Labels(read(t, h, opts.TaskID))
		if opts.IgnoreExtraLabels {
			if slices.Contains(got, "risk:low") || !slices.Contains(got, "bug") || !slices.Contains(got, "risk:high") || !slices.Contains(got, "tier:1") {
				t.Fatalf("labels = %v", got)
			}
		} else if !reflect.DeepEqual(got, []string{"bug", "risk:high", "tier:1"}) {
			t.Fatalf("labels = %v", got)
		}
		apply(t, h, eff(trackerkit.EffectLabelUnset, opts.TaskID, map[string]any{"value": "bug"}))
		got = trackerkit.Labels(read(t, h, opts.TaskID))
		if opts.IgnoreExtraLabels {
			if slices.Contains(got, "bug") || !slices.Contains(got, "risk:high") || !slices.Contains(got, "tier:1") {
				t.Fatalf("labels after unset = %v", got)
			}
		} else if !reflect.DeepEqual(got, []string{"risk:high", "tier:1"}) {
			t.Fatalf("labels = %v", got)
		}
	})

	t.Run("field.set direct and size bucket", func(t *testing.T) {
		h := newOne(t)
		apply(t, h, eff(trackerkit.EffectFieldSet, opts.TaskID, map[string]any{"name": "Area", "value": "core"}))
		sizes := map[string]any{"XS": 50, "S": 150, "M": 400}
		cases := map[int]string{10: "XS", 50: "XS", 51: "S", 400: "M", 9000: "M"}
		for n, want := range cases {
			apply(t, h, eff(trackerkit.EffectFieldSet, opts.TaskID, map[string]any{"name": "Effort", "from": n, "sizes": sizes}))
			if got := read(t, h, opts.TaskID).Fields["Effort"]; got != want {
				t.Fatalf("size %d -> %q, want %q", n, got, want)
			}
		}
		f := read(t, h, opts.TaskID)
		if f.Fields["Area"] != "core" || f.Fields["Subsystem"] != "Harbor" {
			t.Fatalf("fields = %v", f.Fields)
		}
	})

	t.Run("comments put upsert and human reply detection", func(t *testing.T) {
		h := newOne(t)
		apply(t, h, eff(trackerkit.EffectCommentPut, opts.TaskID, map[string]any{"body": "hello"}))
		apply(t, h, eff(trackerkit.EffectCommentUpsert, opts.TaskID, map[string]any{"slot": "plan", "body": "v1"}))
		apply(t, h, eff(trackerkit.EffectCommentUpsert, opts.TaskID, map[string]any{"slot": "plan", "body": "v2"}))
		f := read(t, h, opts.TaskID)
		cs := trackerkit.Comments(f)
		if len(cs) != 2 || !hasBody(cs[1].Body, "v2") || cs[1].Slot != "plan" || !cs[0].IsBot {
			t.Fatalf("comments: %+v", cs)
		}
		if ti(f).LastHumanCommentAfterBot {
			t.Fatal("no human comment yet")
		}
		h.Edit(opts.TaskID, func(tk *trackerkit.Task) {
			tk.Comments = append(tk.Comments, trackerkit.Comment{ID: "h1", Author: "alice", Body: "thanks", CreatedAt: opts.Now()})
		})
		if !ti(read(t, h, opts.TaskID)).LastHumanCommentAfterBot {
			t.Fatal("expected human comment after bot")
		}
		apply(t, h, eff(trackerkit.EffectCommentPut, opts.TaskID, map[string]any{"body": "reply"}))
		if ti(read(t, h, opts.TaskID)).LastHumanCommentAfterBot {
			t.Fatal("bot replied; flag must clear")
		}
	})

	t.Run("assign", func(t *testing.T) {
		h := newOne(t)
		apply(t, h, eff(trackerkit.EffectAssign, opts.TaskID, map[string]any{"value": "bob"}))
		if got := trackerkit.Assignee(read(t, h, opts.TaskID)); got != "bob" {
			t.Fatalf("assignee %q", got)
		}
	})

	t.Run("issue.create links children and ChildrenClosed follows them", func(t *testing.T) {
		h := newOne(t)
		args := map[string]any{"children": []any{
			map[string]any{"title": "Part A", "body": "a", "labels": []any{"x"}},
			map[string]any{"title": "Part B", "fields": map[string]any{"Area": "ui"}},
		}}
		apply(t, h, eff(trackerkit.EffectIssueCreate, opts.TaskID, args))
		apply(t, h, eff(trackerkit.EffectIssueCreate, opts.TaskID, args)) // idempotent retry
		refs, err := h.Tracker.ListActive(ctx, map[string]string{"Subsystem": "Harbor"})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(refs, func(r core.TaskRef) bool { return r.ID == opts.TaskID }) {
			t.Fatalf("parent missing from active = %v", refs)
		}
		kids := others(h, opts.TaskID, refs)
		if len(kids) != 2 {
			t.Fatalf("active = %v, stage-less = %v, want parent + 2 children inheriting scope", refs, kids)
		}
		if ti(read(t, h, opts.TaskID)).ChildrenClosed {
			t.Fatal("children open")
		}
		for _, id := range kids {
			apply(t, h, eff(core.EffectStageSet, id, map[string]any{"value": "done"}))
		}
		if !ti(read(t, h, opts.TaskID)).ChildrenClosed {
			t.Fatal("children closed")
		}
	})

	t.Run("lesson.record and blocker.park", func(t *testing.T) {
		h := newOne(t)
		l := map[string]any{"scope": "project", "target": "AGENTS.md", "text": "run tests first"}
		apply(t, h, eff(trackerkit.EffectLessonRecord, opts.TaskID, l))
		apply(t, h, eff(trackerkit.EffectLessonRecord, opts.TaskID, l))
		f := read(t, h, opts.TaskID)
		if !trackerkit.HasLabel(f, trackerkit.LessonLabel) || len(trackerkit.Comments(f)) != 1 {
			t.Fatalf("lesson: %+v", f)
		}
		apply(t, h, eff(trackerkit.EffectBlockerPark, opts.TaskID, map[string]any{"title": "Need creds", "reason": "no token"}))
		f = read(t, h, opts.TaskID)
		if !trackerkit.HasLabel(f, trackerkit.BlockedLabel) || ti(f).BlockersClosed {
			t.Fatalf("blocked: %+v", f)
		}
		refs, err := h.Tracker.ListActive(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		blockers := others(h, opts.TaskID, refs)
		if len(blockers) != 1 {
			t.Fatalf("active = %v, stage-less = %v, want one blocker", refs, blockers)
		}
		for _, id := range blockers {
			apply(t, h, eff(core.EffectStageSet, id, map[string]any{"value": "done"}))
		}
		if !ti(read(t, h, opts.TaskID)).BlockersClosed {
			t.Fatal("blocker closed")
		}
	})

	t.Run("unsupported effect and missing target error", func(t *testing.T) {
		h := newOne(t)
		if err := h.Tracker.Apply(ctx, eff("bogus", opts.TaskID, nil)); err == nil {
			t.Fatal("want error")
		}
		if err := h.Tracker.Apply(ctx, eff(trackerkit.EffectAssign, "zzz", map[string]any{"value": "x"})); err == nil {
			t.Fatal("want error")
		}
	})

	t.Run("poll emits stage and human comment events since", func(t *testing.T) {
		h := newOne(t)
		before := opts.Now().UTC().Truncate(time.Second).Add(-2 * time.Second)
		apply(t, h, eff(core.EffectStageSet, opts.TaskID, map[string]any{"value": "in-progress"}))
		h.Edit(opts.TaskID, func(tk *trackerkit.Task) {
			tk.Comments = append(tk.Comments, trackerkit.Comment{ID: "h1", Author: "alice", Body: "hi", CreatedAt: opts.Now()})
			tk.UpdatedAt = opts.Now()
		})
		evs, err := h.Tracker.Poll(ctx, map[string]string{"Subsystem": "Harbor"}, before)
		if err != nil {
			t.Fatal(err)
		}
		kinds := map[string]int{}
		for _, e := range evs {
			kinds[e.Kind]++
			if e.Task.ID != opts.TaskID || e.Key == "" {
				t.Fatalf("bad event %+v", e)
			}
		}
		if kinds[core.EventStageChanged] != 1 || kinds[trackerkit.EventHumanComment] != 1 {
			t.Fatalf("events: %v", kinds)
		}
		if evs, _ := h.Tracker.Poll(ctx, nil, opts.Now().Add(time.Hour)); len(evs) != 0 {
			t.Fatalf("future since: %v", evs)
		}
		if evs, _ := h.Tracker.Poll(ctx, map[string]string{"Subsystem": "Other"}, before); len(evs) != 0 {
			t.Fatalf("scope mismatch: %v", evs)
		}
	})

	t.Run("list active filters by scope", func(t *testing.T) {
		h := newOne(t)
		h.Put(&trackerkit.Task{ID: opts.SecondTaskID, Title: "Other", Stage: "todo", Fields: map[string]string{"Subsystem": "Other"}})
		refs, err := h.Tracker.ListActive(ctx, map[string]string{"Subsystem": "Harbor"})
		if err != nil {
			t.Fatal(err)
		}
		if len(refs) != 1 || refs[0].ID != opts.TaskID {
			t.Fatalf("refs = %v", refs)
		}
		if refs, err = h.Tracker.ListActive(ctx, nil); err != nil || len(refs) != 2 {
			t.Fatalf("refs = %v err=%v", refs, err)
		}
	})

	t.Run("concurrent applies are race free", func(t *testing.T) {
		h := newOne(t)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = h.Tracker.Apply(ctx, eff(trackerkit.EffectCommentPut, opts.TaskID, map[string]any{"body": "x"}))
			}()
		}
		wg.Wait()
		if n := len(trackerkit.Comments(read(t, h, opts.TaskID))); n != 8 {
			t.Fatalf("comments = %d", n)
		}
	})

	t.Run("concurrent reads, lists, polls and applies lose no update", func(t *testing.T) {
		h := newOne(t)
		h.Put(&trackerkit.Task{ID: opts.SecondTaskID, Title: "Second", Stage: "todo", Fields: map[string]string{"Subsystem": "Harbor"}})
		const n = 8
		since := opts.Now().Add(-time.Hour)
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
				return h.Tracker.Apply(ctx, eff(trackerkit.EffectLabelSet, opts.TaskID, map[string]any{"value": label}))
			})
			run(func() error {
				return h.Tracker.Apply(ctx, eff(trackerkit.EffectCommentPut, opts.TaskID, map[string]any{"body": label}))
			})
			run(func() error {
				return h.Tracker.Apply(ctx, eff(trackerkit.EffectLabelSet, opts.SecondTaskID, map[string]any{"value": label}))
			})
			run(func() error {
				_, err := h.Tracker.ReadTask(ctx, core.TaskRef{Tracker: opts.TrackerName, ID: opts.TaskID})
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
		for _, id := range []string{opts.TaskID, opts.SecondTaskID} {
			got := trackerkit.Labels(read(t, h, id))
			if opts.IgnoreExtraLabels {
				for i := 0; i < n; i++ {
					label := "l" + string(rune('a'+i))
					if !slices.Contains(got, label) {
						t.Fatalf("%s labels = %v, missing %s", id, got, label)
					}
				}
			} else if len(got) != n {
				t.Fatalf("%s labels = %v, want %d", id, got, n)
			}
		}
		if got := trackerkit.Comments(read(t, h, opts.TaskID)); len(got) != n {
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
		if ref.Tracker != opts.TrackerName || (!opts.GeneratedIDs && ref.ID != opts.SecondTaskID) || ref.ID == "" || ref.ID == opts.TaskID {
			t.Fatalf("ref = %+v", ref)
		}
		f := read(t, h, ref.ID)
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
		if f = read(t, h, ref2.ID); f.Stage != "" || f.Fields == nil {
			t.Fatalf("facts: %+v", f)
		}
		if !opts.NoHistory && len(trackerkit.History(f)) != 0 {
			t.Fatalf("history: %+v", trackerkit.History(f))
		}
	})
}
