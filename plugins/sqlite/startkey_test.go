package sqlite

import (
	"context"
	"fmt"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestStartKeyRunsOnceUnlessCancelledOrLost(t *testing.T) {
	j := openJ(t, jpath(t))
	defer j.Close()
	ctx := context.Background()
	claim := func(id, key string) bool {
		t.Helper()
		ok, err := j.ClaimRun(ctx, core.RunRecord{RunID: core.RunID(id), Tracker: "t", TaskID: "1", Node: "dev", StartKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	finish := func(id string, st core.RunState) {
		t.Helper()
		if err := j.FinishRun(ctx, core.RunID(id), st, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	for i, st := range []core.RunState{core.RunStateSucceeded, core.RunStateFailed} {
		key := fmt.Sprint("run.start:held-", i)
		if !claim(key+"a", key) {
			t.Fatal("first claim of a key")
		}
		finish(key+"a", st)
		if claim(key+"b", key) {
			t.Fatalf("a %s run holds its start key", st)
		}
	}
	for i, st := range []core.RunState{core.RunStateCancelled, core.RunStateLost} {
		key := fmt.Sprint("run.start:free-", i)
		claim(key+"a", key)
		finish(key+"a", st)
		if !claim(key+"b", key) {
			t.Fatalf("a %s run releases its start key", st)
		}
		finish(key+"b", core.RunStateSucceeded)
	}
	taskless := func(id core.RunID) bool {
		ok, _ := j.ClaimRun(ctx, core.RunRecord{RunID: id, Node: "hook", StartKey: "run.start:main:hook:ev-1"})
		return ok
	}
	if !taskless("h1") || taskless("h2") {
		t.Fatal("a taskless start key runs once too")
	}
	if got, _ := j.GetRun(ctx, "h1"); got.StartKey != "run.start:main:hook:ev-1" {
		t.Fatalf("start key round trip = %q", got.StartKey)
	}
}

func TestRunsTableWithoutStartKeyIsMigrated(t *testing.T) {
	p := jpath(t)
	j := openJ(t, p)
	ctx := context.Background()
	if _, err := j.db.Exec(`DROP INDEX runs_one_run_per_start_key; ALTER TABLE runs DROP COLUMN start_key`); err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO runs (run_id, tracker, task_id, node, state, started_at)
		VALUES ('old', 't', '1', 'dev', 'succeeded', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	j.Close()
	j = openJ(t, p)
	defer j.Close()
	if got, err := j.GetRun(ctx, "old"); err != nil || got.StartKey != "" {
		t.Fatalf("old run = %+v, %v", got, err)
	}
	rec := core.RunRecord{RunID: "new", Tracker: "t", TaskID: "1", Node: "dev", StartKey: "k"}
	if ok, err := j.ClaimRun(ctx, rec); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := j.FinishRun(ctx, "new", core.RunStateSucceeded, "", ""); err != nil {
		t.Fatal(err)
	}
	rec.RunID = "again"
	if ok, _ := j.ClaimRun(ctx, rec); ok {
		t.Fatal("the migrated journal must hold start keys")
	}
}
