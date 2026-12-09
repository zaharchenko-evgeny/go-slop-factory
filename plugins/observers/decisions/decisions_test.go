package decisions_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observers/decisions"
)

type stubTracker struct {
	task    core.TaskFacts
	applied []core.Effect
}

func (s *stubTracker) Name() string { return "t" }
func (s *stubTracker) ReadTask(context.Context, core.TaskRef) (core.TaskFacts, error) {
	return s.task, nil
}
func (s *stubTracker) ListActive(context.Context, map[string]string) ([]core.TaskRef, error) {
	return nil, nil
}
func (s *stubTracker) EnsureStages(context.Context, []string) error { return nil }
func (s *stubTracker) Apply(_ context.Context, eff core.Effect) error {
	s.applied = append(s.applied, eff)
	return nil
}
func (s *stubTracker) Poll(context.Context, map[string]string, time.Time) ([]core.Event, error) {
	return nil, nil
}

func TestDecisionsObserverRecordsRedactedTicksAndReplaysDiffs(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "decisions.sqlite")
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{observerkit.Plugin(), decisions.Plugin()} {
		if err := reg.Register(p); err != nil {
			t.Fatalf("Register: %v", err)
		}
	}

	makeDef := func(targetStage string) core.Definition {
		return core.Definition{
			Factory: core.FactoryConfig{
				Name: "replay-demo",
				Config: map[string]any{observerkit.Section: []observerkit.Spec{{
					Name:   "decisions",
					Config: map[string]any{"path": dbPath},
				}}},
				Environments: map[string]core.EnvironmentSpec{
					"main": {Tracker: "t"},
				},
			},
			Workflow: core.WorkflowConfig{
				Stages: core.StagesConfig{
					Final: []string{"done", "not-actionable"},
					Waiting: map[string]core.WaitingStageSpec{
						"ready": {Wait: "true"},
					},
				},
				Rules: []core.RawRule{{
					ID:   "route-ready",
					On:   []string{core.EventStageChanged},
					When: `task.stage == "ready"`,
					Do:   []map[string]any{{"stage.set": targetStage}},
				}},
			},
		}
	}

	cwV1, err := core.Compile(makeDef("done"), reg)
	if err != nil {
		t.Fatalf("Compile v1: %v", err)
	}
	obs, err := observerkit.Open(context.Background(), cwV1.Definition, reg)
	if err != nil {
		t.Fatalf("OpenObserver: %v", err)
	}
	tr := &stubTracker{
		task: core.TaskFacts{
			ID:      "42",
			Tracker: "t",
			Stage:   "ready",
			Data:    map[string]any{"body": "leaked token ghp_1234567890abcdefghijklmnop1234567890"},
		},
	}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	eng, err := core.NewEngine(cwV1, reg, core.EngineOptions{
		Observer: obs,
		Trackers: map[string]core.Tracker{"t": tr},
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	ev := core.Event{Key: "ev1", Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "t", ID: "42"}, At: now}

	// Dry-run ticks must not be persisted.
	if _, err := eng.Tick(context.Background(), ev, nil, core.ProcessOpts{DryRun: true}); err != nil {
		t.Fatalf("dry-run Tick: %v", err)
	}
	// Live tick persists one redacted decision record.
	if _, err := eng.Tick(context.Background(), ev, nil, core.ProcessOpts{}); err != nil {
		t.Fatalf("live Tick: %v", err)
	}
	if err := obs.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Verify SQLite table contents, secret redaction, and direct SQL queryability.
	store, err := decisions.OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer store.Close(context.Background())

	recs, err := store.List(context.Background(), time.Time{}, 0)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("want 1 recorded live tick (dry-run excluded), got %d", len(recs))
	}
	body, _ := recs[0].Facts.Task.Data["body"].(string)
	if strings.Contains(body, "ghp_1234567890") {
		t.Fatalf("secret was not redacted before persistence: %q", body)
	}
	if len(recs[0].Effects) != 1 || recs[0].Applied != 1 {
		t.Fatalf("want 1 applied effect, got effects=%d applied=%d", len(recs[0].Effects), recs[0].Applied)
	}

	// Replay against v1 must produce zero diffs.
	if diffs := observerkit.ReplayDecisions(cwV1, recs); len(diffs) != 0 {
		t.Fatalf("want 0 diffs against identical workflow, got %+v", diffs)
	}

	// Replay against v2 (routing to not-actionable instead of done) must detect 1 diff.
	cwV2, err := core.Compile(makeDef("not-actionable"), reg)
	if err != nil {
		t.Fatalf("Compile v2: %v", err)
	}
	diffs := observerkit.ReplayDecisions(cwV2, recs)
	if len(diffs) != 1 {
		t.Fatalf("want 1 diff against v2 workflow, got %d", len(diffs))
	}
	if diffs[0].OldEffects[0] == diffs[0].NewEffects[0] {
		t.Fatalf("expected changed effect key, got old=%v new=%v", diffs[0].OldEffects, diffs[0].NewEffects)
	}

	// Verify SQL funnel query runs directly on the decisions table.
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM decisions WHERE event_kind = 'stage.changed' AND applied = 1`).Scan(&count); err != nil {
		t.Fatalf("SQL funnel query failed: %v", err)
	}
	if count != 1 {
		t.Fatalf("want count=1, got %d", count)
	}
}

func TestDecisionsDefaultPathMatchesResolvePath(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{observerkit.Plugin(), decisions.Plugin()} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:         "default-path-demo",
			Config:       map[string]any{observerkit.Section: []observerkit.Spec{{Name: "decisions"}}},
			Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "t"}},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done"},
				Waiting: map[string]core.WaitingStageSpec{"ready": {Wait: "true"}},
			},
			Rules: []core.RawRule{{
				ID:   "finish",
				On:   []string{core.EventStageChanged},
				When: `task.stage == "ready"`,
				Do:   []map[string]any{{"stage.set": "done"}},
			}},
		},
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	obs, err := observerkit.Open(context.Background(), def, reg)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{
		Observer: obs,
		Trackers: map[string]core.Tracker{"t": &stubTracker{task: core.TaskFacts{ID: "1", Tracker: "t", Stage: "ready"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if _, err := eng.Tick(context.Background(), core.Event{Key: "e1", Kind: core.EventStageChanged, Environment: "main", Task: core.TaskRef{Tracker: "t", ID: "1"}}, nil, core.ProcessOpts{}); err != nil {
		t.Fatal(err)
	}
	_ = obs.Close(context.Background())

	store, err := decisions.OpenStore(decisions.ResolvePath(def))
	if err != nil {
		t.Fatalf("OpenStore(ResolvePath): %v", err)
	}
	defer store.Close(context.Background())
	recs, err := store.List(context.Background(), time.Time{}, 0)
	if err != nil || len(recs) != 1 {
		t.Fatalf("expected ResolvePath to read 1 recorded decision, got len=%d err=%v", len(recs), err)
	}
}
