package sqlite

import (
	"context"
	"database/sql"
	"fmt"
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

func delivery(key string) core.Delivery {
	return core.Delivery{Event: core.Event{Key: key, Kind: core.EventManual, Task: core.TaskRef{Tracker: "t", ID: "1"}}}
}

func TestEventDedup(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()
	if ok, err := j.AcceptEvent(ctx, delivery("k1")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.AcceptEvent(ctx, delivery("k1")); ok || err != nil {
		t.Fatal("duplicate must be rejected", ok, err)
	}
	if _, err := j.AcceptEvent(ctx, core.Delivery{}); err == nil {
		t.Fatal("empty key")
	}
}

func TestEventLifecycle(t *testing.T) {
	p := jpath(t)
	j := openJ(t, p)
	ctx := context.Background()
	fin := core.Delivery{
		Event: core.Event{Key: "run.finished|r1", Kind: core.EventRunFinished, Environment: "main",
			Task: core.TaskRef{Tracker: "t", ID: "1"}, Data: map[string]any{"node": "dev", "outcome": "done"}},
		Run: &core.RunFacts{ActiveRunID: "r1", Node: "dev", Outcome: "done", AgentRuns: 2, Data: map[string]any{"summary": "ok"}},
	}
	for _, d := range []core.Delivery{fin, delivery("done"), delivery("poison")} {
		if ok, err := j.AcceptEvent(ctx, d); !ok || err != nil {
			t.Fatal(d.Event.Key, ok, err)
		}
	}
	if err := j.CompleteEvent(ctx, "done"); err != nil {
		t.Fatal(err)
	}
	if err := j.CompleteEvent(ctx, "missing"); err != core.ErrNotFound {
		t.Fatalf("complete missing = %v", err)
	}
	for i := 1; i <= 3; i++ {
		retired, err := j.FailEvent(ctx, "poison", "boom", 3)
		if err != nil || retired != (i == 3) {
			t.Fatalf("attempt %d: retired=%v err=%v", i, retired, err)
		}
	}
	if _, err := j.FailEvent(ctx, "poison", "again", 3); err != core.ErrNotFound {
		t.Fatalf("a retired event takes no more attempts, got %v", err)
	}
	j.Close()

	j = openJ(t, p) // pending deliveries survive a restart with their full payload
	defer j.Close()
	pending, err := j.PendingEvents(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	got := pending[0]
	if got.Event.Key != fin.Event.Key || got.Event.Environment != "main" || got.Event.Data["outcome"] != "done" ||
		got.Run == nil || got.Run.ActiveRunID != "r1" || got.Run.AgentRuns != 2 || got.Run.Data["summary"] != "ok" {
		t.Fatalf("round trip = %+v run %+v", got, got.Run)
	}

	if done, err := j.EffectApplied(ctx, "ev", "e1"); done || err != nil {
		t.Fatal(done, err)
	}
	for i := 0; i < 2; i++ { // idempotent
		if err := j.MarkEffectApplied(ctx, "ev", "e1"); err != nil {
			t.Fatal(err)
		}
	}
	if done, _ := j.EffectApplied(ctx, "ev", "e1"); !done {
		t.Fatal("e1 must be applied for ev")
	}
	if done, _ := j.EffectApplied(ctx, "other", "e1"); done {
		t.Fatal("the ledger is scoped by event key")
	}
}

func TestCountRunsExcludesCancelledRuns(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()
	for i, r := range []struct {
		task, node string
		st         core.RunState
	}{{"1", "dev", core.RunStateSucceeded}, {"1", "dev", core.RunStateFailed}, {"1", "review", core.RunStateSucceeded},
		{"1", "dev", core.RunStateCancelled}, {"2", "dev", core.RunStateSucceeded}, {"1", "dev", core.RunStateRunning}} {
		id := core.RunID("r" + string(rune('a'+i)))
		if ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: id, Tracker: "t", TaskID: r.task, Node: r.node}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if r.st != core.RunStateRunning {
			if err := j.FinishRun(ctx, id, r.st, "", ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	c, err := j.CountRuns(ctx, core.TaskRef{Tracker: "t", ID: "1"})
	if err != nil || c.Total != 4 || c.ByNode["dev"] != 3 || c.ByNode["review"] != 1 {
		t.Fatalf("counts = %+v, %v", c, err)
	}
}

func TestLegacyInboxAndOutboxAreMigrated(t *testing.T) {
	p := jpath(t)
	db, err := sql.Open("sqlite", "file:"+p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TABLE inbox (event_key TEXT PRIMARY KEY, kind TEXT NOT NULL, task_ref TEXT NOT NULL DEFAULT '', accepted_at TEXT NOT NULL);
		CREATE TABLE outbox (effect_key TEXT PRIMARY KEY, kind TEXT NOT NULL, payload_json TEXT NOT NULL, created_at TEXT NOT NULL, applied_at TEXT);
		INSERT INTO inbox VALUES ('old-event', 'manual', 't:1', '2026-01-01T00:00:00Z');
		INSERT INTO outbox VALUES ('old-effect', 'notify', '{}', '2026-01-01T00:00:00Z', NULL);`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	j := openJ(t, p)
	defer j.Close()
	ctx := context.Background()
	var tables int
	if err := j.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('inbox', 'outbox')`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("legacy tables left: %d, %v", tables, err)
	}
	if ok, err := j.AcceptEvent(ctx, delivery("old-event")); ok || err != nil {
		t.Fatalf("a migrated key must stay deduplicated: ok=%v err=%v", ok, err)
	}
	if pending, err := j.PendingEvents(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("migrated events are complete, pending = %+v, %v", pending, err)
	}
	if ok, err := j.AcceptEvent(ctx, delivery("new-event")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	j.Close()
	j = openJ(t, p) // reopening a migrated journal is a no-op
	defer j.Close()
	if pending, _ := j.PendingEvents(ctx); len(pending) != 1 || pending[0].Event.Key != "new-event" {
		t.Fatalf("pending = %+v", pending)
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

func TestJournalDeletedAndReopened(t *testing.T) {
	s := jpath(t)
	ctx := context.Background()
	j := openJ(t, s)
	j.ClaimRun(ctx, core.RunRecord{RunID: "r1", Tracker: "t", TaskID: "1"})
	j.AcceptEvent(ctx, delivery("k"))
	j.Close()
	for _, suf := range []string{"", "-wal", "-shm"} {
		os.Remove(s + suf)
	}
	j = openJ(t, s)
	defer j.Close()
	if runs, err := j.ListRuns(ctx, 10); err != nil || len(runs) != 0 {
		t.Fatalf("%v %v", runs, err)
	}
	if ok, _ := j.AcceptEvent(ctx, delivery("k")); !ok {
		t.Fatal("events must be empty after reset")
	}
	if ok, _ := j.ClaimRun(ctx, core.RunRecord{RunID: "r9", Tracker: "t", TaskID: "1"}); !ok {
		t.Fatal("claim after reset")
	}
}

func TestConcurrentOpensOfFreshJournalSucceed(t *testing.T) {
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		p := jpath(t)
		const n = 4
		errs := make(chan error, n)
		for k := 0; k < n; k++ {
			go func() {
				j, err := openJournal(p)
				if err == nil {
					_, err = j.ClaimRun(ctx, core.RunRecord{RunID: core.RunID(fmt.Sprint("r", k)), Tracker: "t", TaskID: fmt.Sprint(k)})
					j.Close()
				}
				errs <- err
			}()
		}
		for k := 0; k < n; k++ {
			if err := <-errs; err != nil {
				t.Fatalf("attempt %d: %v", i, err)
			}
		}
	}
}

func TestOpeningCurrentJournalWritesNothing(t *testing.T) {
	p := jpath(t)
	j := openJ(t, p)
	defer j.Close()
	ctx := context.Background()
	conn, err := j.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	version := func() int64 {
		var v int64
		if err := conn.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := version()
	openJ(t, p).Close()
	if after := version(); after != before {
		t.Fatalf("reopening a current journal changed the database (data_version %d -> %d)", before, after)
	}
}
