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
	kittest.Run(t, func(t *testing.T, path string) core.Journal { return openJ(t, path) })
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
