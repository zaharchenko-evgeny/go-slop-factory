package sqlite

import (
	"context"
	"database/sql"
	"errors"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

var _ core.StageEntryJournal = (*Journal)(nil)

// StageEntries returns the number of the task's current stage entry. A task this journal recorded
// nothing for is in its first entry, so its count is never 0: run.start keys written before the
// journal kept stage entries carry 0 and cannot collide with it.
func (j *Journal) StageEntries(ctx context.Context, envName string, ref core.TaskRef) (int, error) {
	var n int
	err := j.db.QueryRowContext(ctx,
		`SELECT entries FROM stage_entries WHERE environment = ? AND tracker = ? AND task_id = ?`,
		envName, ref.Tracker, ref.ID).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	if err != nil {
		return 0, err
	}
	return n + 1, nil
}

// EnterStage records one more stage entry for the task.
func (j *Journal) EnterStage(ctx context.Context, envName string, ref core.TaskRef) error {
	if ref.ID == "" {
		return nil
	}
	_, err := j.db.ExecContext(ctx,
		`INSERT INTO stage_entries (environment, tracker, task_id, entries) VALUES (?,?,?,1)
		ON CONFLICT (environment, tracker, task_id) DO UPDATE SET entries = entries + 1`,
		envName, ref.Tracker, ref.ID)
	return err
}
