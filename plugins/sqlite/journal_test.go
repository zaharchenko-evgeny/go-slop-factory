package sqlite

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func jpath(t *testing.T) string { return filepath.Join(t.TempDir(), "journal.db") }

func openJ(t *testing.T, dir string) *Journal {
	t.Helper()
	j, err := openJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestEventDedup(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()
	ev := core.Event{Key: "k1", Kind: core.EventManual, Task: core.TaskRef{Tracker: "t", ID: "1"}}
	if ok, err := j.AcceptEvent(ctx, ev); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.AcceptEvent(ctx, ev); ok || err != nil {
		t.Fatal("duplicate must be rejected", ok, err)
	}
	if _, err := j.AcceptEvent(ctx, core.Event{}); err == nil {
		t.Fatal("empty key")
	}
}

func TestActiveRunUniquenessPerTaskAndNode(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()
	a := core.RunRecord{RunID: "r1", Tracker: "t", TaskID: "1", Node: "implement-a"}
	aDup := core.RunRecord{RunID: "r1b", Tracker: "t", TaskID: "1", Node: "implement-a"}
	b := core.RunRecord{RunID: "r2", Tracker: "t", TaskID: "1", Node: "implement-b"}
	other := core.RunRecord{RunID: "r3", Tracker: "t", TaskID: "2", Node: "implement-a"}
	if ok, err := j.ClaimRun(ctx, a); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.ClaimRun(ctx, aDup); ok || err != nil {
		t.Fatal("second active run for same task and node must be refused", ok, err)
	}
	if ok, _ := j.ClaimRun(ctx, a); ok {
		t.Fatal("same run id twice")
	}
	if ok, err := j.ClaimRun(ctx, b); !ok || err != nil {
		t.Fatal("different node on same task must be allowed concurrently", ok, err)
	}
	if ok, _ := j.ClaimRun(ctx, other); !ok {
		t.Fatal("different task is independent")
	}
	if err := j.UpdateRunState(ctx, "r1", core.RunStateRunning, "ext-9"); err != nil {
		t.Fatal(err)
	}
	if act, _ := j.ListActiveRuns(ctx); len(act) != 3 {
		t.Fatalf("active=%d, want 3", len(act))
	}
	if err := j.FinishRun(ctx, "r1", core.RunStateSucceeded, "done", "ok"); err != nil {
		t.Fatal(err)
	}
	got, err := j.GetRun(ctx, "r1")
	if err != nil || got.State != core.RunStateSucceeded || got.ExternalID != "ext-9" || got.Outcome != "done" || got.FinishedAt.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	if ok, _ := j.ClaimRun(ctx, aDup); !ok {
		t.Fatal("claim for same node must work after the previous run finished")
	}
	if runs, _ := j.ListRuns(ctx, 2); len(runs) != 2 {
		t.Fatal("limit")
	}
	if _, err := j.GetRun(ctx, "nope"); err != core.ErrNotFound {
		t.Fatal(err)
	}
	if err := j.FinishRun(ctx, "nope", core.RunStateFailed, "", ""); err != core.ErrNotFound {
		t.Fatal(err)
	}
}

func TestLegacySingleTaskIndexIsMigrated(t *testing.T) {
	p := jpath(t)
	j := openJ(t, p)
	if _, err := j.db.Exec(`DROP INDEX runs_one_active_per_task_node;
		CREATE UNIQUE INDEX runs_one_active_per_task ON runs (tracker, task_id) WHERE state IN ('pending', 'running')`); err != nil {
		t.Fatal(err)
	}
	j.Close()

	j = openJ(t, p)
	defer j.Close()
	ctx := context.Background()
	if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: "r1", Tracker: "t", TaskID: "1", Node: "a"}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: "r2", Tracker: "t", TaskID: "1", Node: "b"}); !ok || err != nil {
		t.Fatalf("migrated journal must allow parallel nodes on same task: ok=%v err=%v", ok, err)
	}
}

func TestOutboxPendingToApplied(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()
	effs := []core.Effect{
		{Key: "e1", Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", ID: "1"}, Args: map[string]any{"stage": "done"}},
		{Key: "e2", Kind: core.EffectNotify},
	}
	if err := j.RecordPending(ctx, effs); err != nil {
		t.Fatal(err)
	}
	if err := j.RecordPending(ctx, effs[:1]); err != nil { // idempotent
		t.Fatal(err)
	}
	p, err := j.PendingEffects(ctx)
	if err != nil || len(p) != 2 || p[0].Key != "e1" || p[0].Args["stage"] != "done" || p[0].Target.ID != "1" {
		t.Fatalf("%+v %v", p, err)
	}
	if err := j.MarkApplied(ctx, "e1"); err != nil {
		t.Fatal(err)
	}
	if p, _ = j.PendingEffects(ctx); len(p) != 1 || p[0].Key != "e2" {
		t.Fatalf("%+v", p)
	}
}

func TestJournalDeletedAndReopened(t *testing.T) {
	s := jpath(t)
	ctx := context.Background()
	j := openJ(t, s)
	j.ClaimRun(ctx, core.RunRecord{RunID: "r1", Tracker: "t", TaskID: "1"})
	j.AcceptEvent(ctx, core.Event{Key: "k"})
	j.Close()
	for _, suf := range []string{"", "-wal", "-shm"} {
		os.Remove(s + suf)
	}
	j = openJ(t, s)
	defer j.Close()
	if runs, err := j.ListRuns(ctx, 10); err != nil || len(runs) != 0 {
		t.Fatalf("%v %v", runs, err)
	}
	if ok, _ := j.AcceptEvent(ctx, core.Event{Key: "k"}); !ok {
		t.Fatal("inbox must be empty after reset")
	}
	if ok, _ := j.ClaimRun(ctx, core.RunRecord{RunID: "r9", Tracker: "t", TaskID: "1"}); !ok {
		t.Fatal("claim after reset")
	}
}

func TestJournalPersistsMetadataAndMigratesLegacySchema(t *testing.T) {
	s := jpath(t)
	db, err := sql.Open("sqlite", "file:"+s)
	if err != nil {
		t.Fatal(err)
	}
	legacy := `CREATE TABLE runs (
		run_id TEXT PRIMARY KEY, factory TEXT NOT NULL DEFAULT '', environment TEXT NOT NULL DEFAULT '',
		tracker TEXT NOT NULL DEFAULT '', task_id TEXT NOT NULL DEFAULT '', node TEXT NOT NULL DEFAULT '',
		executor TEXT NOT NULL DEFAULT '', state TEXT NOT NULL, external_id TEXT NOT NULL DEFAULT '',
		started_at TEXT NOT NULL, finished_at TEXT, outcome TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT ''
	);`
	if _, err := db.Exec(legacy); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()

	j := openJ(t, s)
	defer j.Close()
	ctx := context.Background()
	want := core.RunRecord{
		RunID: "r-meta", Factory: "f", Environment: "e", Tracker: "t", TaskID: "7",
		Stage: "in-dev", Node: "implement", Agent: "dev", Model: "sonnet", Harness: "claude", Executor: "worktree",
	}
	if ok, err := j.ClaimRun(ctx, want); !ok || err != nil {
		t.Fatalf("ClaimRun: %v %v", ok, err)
	}
	got, err := j.GetRun(ctx, "r-meta")
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.Stage != want.Stage || got.Agent != want.Agent || got.Model != want.Model || got.Harness != want.Harness {
		t.Fatalf("metadata mismatch: got %+v, want %+v", got, want)
	}
}

func TestJournalRecordRunUsageAndTaskUsageProvider(t *testing.T) {
	s := jpath(t)
	j := openJ(t, s)
	defer j.Close()
	ctx := context.Background()

	var rec core.UsageRecorder = j
	var stats core.RunStatsProvider = j

	if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: "r1", Environment: "main", Tracker: "gh", TaskID: "42", Stage: "in-dev", Node: "dev"}); !ok || err != nil {
		t.Fatalf("ClaimRun r1: %v %v", ok, err)
	}
	if err := rec.RecordRunUsage(ctx, "r1", core.RunUsage{InputTokens: 1000, OutputTokens: 200, CacheTokens: 50, CostUSD: 1.50}); err != nil {
		t.Fatalf("RecordRunUsage r1: %v", err)
	}
	if err := j.FinishRun(ctx, "r1", core.RunStateSucceeded, "done", ""); err != nil {
		t.Fatal(err)
	}

	if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: "r2", Environment: "main", Tracker: "gh", TaskID: "42", Stage: "changes-requested", Node: "fix"}); !ok || err != nil {
		t.Fatalf("ClaimRun r2: %v %v", ok, err)
	}
	if err := rec.RecordRunUsage(ctx, "r2", core.RunUsage{InputTokens: 500, OutputTokens: 100, CostUSD: 0.75}); err != nil {
		t.Fatalf("RecordRunUsage r2: %v", err)
	}
	if err := j.FinishRun(ctx, "r2", core.RunStateSucceeded, "done", ""); err != nil {
		t.Fatal(err)
	}
	// A merge-conflict update run on changes-requested must NOT count as a fix round.
	if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: "r3", Environment: "main", Tracker: "gh", TaskID: "42", Stage: "changes-requested", Node: "update"}); !ok || err != nil {
		t.Fatalf("ClaimRun r3: %v %v", ok, err)
	}
	if err := j.FinishRun(ctx, "r3", core.RunStateSucceeded, "resolved", ""); err != nil {
		t.Fatal(err)
	}

	gotRun, err := j.GetRun(ctx, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if gotRun.Usage.InputTokens != 1000 || gotRun.Usage.OutputTokens != 200 || gotRun.Usage.CacheTokens != 50 || gotRun.Usage.CostUSD != 1.50 {
		t.Fatalf("GetRun usage mismatch: %+v", gotRun.Usage)
	}

	tu, err := stats.TaskUsage(ctx, "main", core.TaskRef{Tracker: "gh", ID: "42"})
	if err != nil {
		t.Fatalf("TaskUsage: %v", err)
	}
	if tu.AgentRuns != 3 || tu.FixRounds != 1 || tu.TokensIn != 1500 || tu.TokensOut != 300 || tu.CostUSD != 2.25 {
		t.Fatalf("unexpected TaskUsage: %+v", tu)
	}

	// Verify registry construction via RegisterRunStats.
	reg := core.NewRegistry()
	if err := reg.Register(Plugin()); err != nil {
		t.Fatal(err)
	}
	prov, err := reg.NewRunStats("sqlite", core.RunStatsConfig{Path: s})
	if err != nil {
		t.Fatalf("NewRunStats: %v", err)
	}
	if closer, ok := prov.(interface{ Close() error }); ok {
		defer closer.Close()
	}
	tu2, err := prov.TaskUsage(ctx, "main", core.TaskRef{Tracker: "gh", ID: "42"})
	if err != nil || tu2 != tu {
		t.Fatalf("registry RunStatsProvider mismatch: %+v (err=%v)", tu2, err)
	}
}
