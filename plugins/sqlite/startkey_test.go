package sqlite

import (
	"context"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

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
	rec := runtimekit.RunRecord{RunID: "new", Tracker: "t", TaskID: "1", Node: "dev", StartKey: "k"}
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
