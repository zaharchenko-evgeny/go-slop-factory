package orchestratorkit

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// openMemRuns returns one memRuns per path, so the suites' reopen sees what the process stored.
func openMemRuns(t *testing.T) kittest.OpenRuns {
	reg := core.NewRegistry()
	if err := reg.Register(none.Plugin()); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	stores := map[string]*memRuns{}
	return func(t *testing.T, path string) kittest.RunStoreCloser {
		mu.Lock()
		defer mu.Unlock()
		if m, ok := stores[path]; ok {
			return m
		}
		j, err := reg.NewJournal(none.Name, core.JournalConfig{Path: path})
		if err != nil {
			t.Fatal(err)
		}
		stores[path] = newMemRuns(j)
		return stores[path]
	}
}

func TestMemRunsPassesRunStoreSuite(t *testing.T) {
	kittest.RunStoreSuite(t, openMemRuns(t))
}

func TestMemRunsStageEntries(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(none.Plugin()); err != nil {
		t.Fatal(err)
	}
	j, err := reg.NewJournal(none.Name, core.JournalConfig{})
	if err != nil {
		t.Fatal(err)
	}
	m := newMemRuns(j)
	ctx := context.Background()
	ref := core.TaskRef{Tracker: "tasks", ID: "T-1"}
	other := core.TaskRef{Tracker: "tasks", ID: "T-2"}
	if got, err := m.StageEntries(ctx, "main", ref); err != nil || got != 1 {
		t.Fatalf("initial StageEntries = %d, %v; want 1", got, err)
	}
	if err := m.EnterStage(ctx, "main", ref); err != nil {
		t.Fatal(err)
	}
	if got, err := m.StageEntries(ctx, "main", ref); err != nil || got != 2 {
		t.Fatalf("after EnterStage = %d, %v; want 2", got, err)
	}
	if got, err := m.StageEntries(ctx, "main", other); err != nil || got != 1 {
		t.Fatalf("other task StageEntries = %d, %v; want 1", got, err)
	}
}

func TestMemRunsTaskUsageCountsLikeSqlite(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(none.Plugin()); err != nil {
		t.Fatal(err)
	}
	j, err := reg.NewJournal(none.Name, core.JournalConfig{})
	if err != nil {
		t.Fatal(err)
	}
	m := newMemRuns(j)
	ctx := context.Background()
	ref := core.TaskRef{Tracker: "tasks", ID: "T-1"}
	start := time.Now()
	runs := []struct {
		id, env, node, task string
		final               core.RunState
		cost                float64
	}{
		{"r1", "main", "dev", "T-1", core.RunStateSucceeded, 1.25},
		{"r2", "main", "fix", "T-1", core.RunStateFailed, 0.50},
		{"r3", "main", "fix", "T-1", core.RunStateLost, 0.10},      // usage counts, run does not
		{"r4", "main", "dev", "T-1", core.RunStateCancelled, 9.00}, // ignored
		{"r5", "other", "dev", "T-1", core.RunStateSucceeded, 4.00},
		{"r6", "main", "dev", "T-2", core.RunStateSucceeded, 4.00},
	}
	for i, r := range runs {
		rec := runtimekit.RunRecord{RunID: core.RunID(r.id), Environment: r.env, Tracker: "tasks", TaskID: r.task, Node: r.node, StartedAt: start.Add(time.Duration(i) * time.Second)}
		if ok, err := m.ClaimRun(ctx, rec); err != nil || !ok {
			t.Fatalf("ClaimRun %s = %v, %v", r.id, ok, err)
		}
		if err := m.RecordRunUsage(ctx, rec.RunID, core.RunUsage{InputTokens: 10, OutputTokens: 2, CostUSD: r.cost}); err != nil {
			t.Fatal(err)
		}
		if err := m.FinishRun(ctx, rec.RunID, r.final, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.RecordRunUsage(ctx, "missing", core.RunUsage{CostUSD: 1}); !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("RecordRunUsage(missing) = %v, want ErrNotFound", err)
	}
	if got, err := m.GetRun(ctx, "r1"); err != nil || got.Usage.CostUSD != 1.25 {
		t.Fatalf("GetRun(r1).Usage = %+v, %v", got.Usage, err)
	}

	got, err := m.TaskUsage(ctx, "main", ref, []string{"fix"})
	if err != nil {
		t.Fatal(err)
	}
	want := core.TaskUsage{AgentRuns: 2, FixRounds: 1, TokensIn: 30, TokensOut: 6, CostUSD: 1.85}
	if got.AgentRuns != want.AgentRuns || got.FixRounds != want.FixRounds || got.TokensIn != want.TokensIn || got.TokensOut != want.TokensOut || math.Abs(got.CostUSD-want.CostUSD) > 1e-9 {
		t.Fatalf("TaskUsage(main) = %+v, want %+v", got, want)
	}
	if got, err := m.TaskUsage(ctx, "", ref, nil); err != nil || got.AgentRuns != 3 || got.FixRounds != 0 {
		t.Fatalf("TaskUsage(any env) = %+v, %v; want 3 runs, 0 fix rounds", got, err)
	}
}
