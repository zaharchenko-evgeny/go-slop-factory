package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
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

func TestJournalKit(t *testing.T) {
	kittest.Run(t, func(t *testing.T, path string) core.DeliveryJournal { return openJ(t, path) })
}

func TestRunStoreKit(t *testing.T) {
	kittest.RunStoreSuite(t, func(t *testing.T, path string) kittest.RunStoreCloser { return openJ(t, path) })
}

func delivery(key string) core.Delivery {
	return core.Delivery{Event: core.Event{Key: key, Kind: core.EventManual, Task: core.TaskRef{Tracker: "t", ID: "1"}}}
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
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "r1", Tracker: "t", TaskID: "1", Node: "a"}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "r2", Tracker: "t", TaskID: "1", Node: "b"}); !ok || err != nil {
		t.Fatalf("migrated journal must allow parallel nodes on same task: ok=%v err=%v", ok, err)
	}
}

// A journal written before session_id kept the session in recovery_json and pending output in
// completion_json. It opens, its runs keep their session and branch, and the old columns are ignored.
func TestJournalWithRecoveryAndCompletionColumnsIsMigrated(t *testing.T) {
	p := jpath(t)
	j := openJ(t, p)
	if _, err := j.db.Exec(`ALTER TABLE runs DROP COLUMN session_id;
		ALTER TABLE runs DROP COLUMN branch;
		ALTER TABLE runs ADD COLUMN recovery_json TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN completion_json TEXT NOT NULL DEFAULT '';
		CREATE INDEX runs_pending_completion ON runs (started_at) WHERE completion_json != '';
		INSERT INTO runs (run_id, tracker, task_id, node, state, started_at, recovery_json, completion_json) VALUES
			('saved', 't', '1', 'a', 'succeeded', '2026-01-01T00:00:00Z', '{"session_id":"s1","branch":"b1","definition_hash":"h"}', ''),
			('broken', 't', '2', 'a', 'running', '2026-01-01T00:00:00Z', 'not json', '{"state":"succeeded"}')`); err != nil {
		t.Fatal(err)
	}
	j.Close()

	j = openJ(t, p)
	defer j.Close()
	ctx := context.Background()
	if got, err := j.GetRun(ctx, "saved"); err != nil || got.SessionID != "s1" || got.Branch != "b1" {
		t.Fatalf("saved run = %+v, %v; want session s1 on branch b1", got, err)
	}
	if got, err := j.GetRun(ctx, "broken"); err != nil || got.SessionID != "" || !got.Active() {
		t.Fatalf("run with unreadable recovery = %+v, %v; want it active without a session", got, err)
	}
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "new", Tracker: "t", TaskID: "3", Node: "a", SessionID: "s3"}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	var index int
	if err := j.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'runs_pending_completion'`).Scan(&index); err != nil || index != 0 {
		t.Fatalf("runs_pending_completion index left: %d, %v", index, err)
	}
	var current bool
	if err := j.db.QueryRow(schemaCurrent).Scan(&current); err != nil || !current {
		t.Fatalf("migrated schema current = %v, %v", current, err)
	}
}

func TestJournalDeletedAndReopened(t *testing.T) {
	s := jpath(t)
	ctx := context.Background()
	j := openJ(t, s)
	j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "r1", Tracker: "t", TaskID: "1"})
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
	if ok, _ := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "r9", Tracker: "t", TaskID: "1"}); !ok {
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
					_, err = j.ClaimRun(ctx, runtimekit.RunRecord{RunID: core.RunID(fmt.Sprint("r", k)), Tracker: "t", TaskID: fmt.Sprint(k)})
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
	want := runtimekit.RunRecord{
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

	var rec runtimekit.UsageRecorder = j
	var stats core.RunStatsProvider = j

	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "r1", Environment: "main", Tracker: "gh", TaskID: "42", Stage: "in-dev", Node: "dev"}); !ok || err != nil {
		t.Fatalf("ClaimRun r1: %v %v", ok, err)
	}
	if err := rec.RecordRunUsage(ctx, "r1", core.RunUsage{InputTokens: 1000, OutputTokens: 200, CacheTokens: 50, CostUSD: 1.50}); err != nil {
		t.Fatalf("RecordRunUsage r1: %v", err)
	}
	if err := j.FinishRun(ctx, "r1", core.RunStateSucceeded, "done", ""); err != nil {
		t.Fatal(err)
	}

	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "r2", Environment: "main", Tracker: "gh", TaskID: "42", Stage: "changes-requested", Node: "fix"}); !ok || err != nil {
		t.Fatalf("ClaimRun r2: %v %v", ok, err)
	}
	if err := rec.RecordRunUsage(ctx, "r2", core.RunUsage{InputTokens: 500, OutputTokens: 100, CostUSD: 0.75}); err != nil {
		t.Fatalf("RecordRunUsage r2: %v", err)
	}
	if err := j.FinishRun(ctx, "r2", core.RunStateSucceeded, "done", ""); err != nil {
		t.Fatal(err)
	}
	// A merge-conflict update run on changes-requested must NOT count as a fix round.
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "r3", Environment: "main", Tracker: "gh", TaskID: "42", Stage: "changes-requested", Node: "update"}); !ok || err != nil {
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

	tu, err := stats.TaskUsage(ctx, "main", core.TaskRef{Tracker: "gh", ID: "42"}, []string{"fix"})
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
	tu2, err := prov.TaskUsage(ctx, "main", core.TaskRef{Tracker: "gh", ID: "42"}, []string{"fix"})
	if err != nil || tu2 != tu {
		t.Fatalf("registry RunStatsProvider mismatch: %+v (err=%v)", tu2, err)
	}
}
