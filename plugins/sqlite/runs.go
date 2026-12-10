package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// ClaimRun inserts rec unless its (task, node) already has an active run, a run that was neither
// cancelled nor lost holds its start key, or the run id exists. It reports whether it claimed.
func (j *Journal) ClaimRun(ctx context.Context, rec runtimekit.RunRecord) (bool, error) {
	if rec.RunID == "" {
		return false, errors.New("run id must not be empty")
	}
	if rec.State == "" {
		rec.State = core.RunStatePending
	}
	if !rec.Active() {
		return false, fmt.Errorf("cannot claim run in state %q", rec.State)
	}
	if rec.StartedAt.IsZero() {
		rec.StartedAt = time.Now()
	}
	recovery, err := encodeRecovery(rec.Recovery)
	if err != nil {
		return false, err
	}
	completion, err := encodeCompletion(rec.Completion)
	if err != nil {
		return false, err
	}
	res, err := j.db.ExecContext(ctx, `INSERT INTO runs
		(run_id, factory, environment, tracker, task_id, stage, node, agent, model, harness, executor, start_key, state, external_id, recovery_json, completion_json, started_at, outcome, note)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		string(rec.RunID), rec.Factory, rec.Environment, rec.Tracker, rec.TaskID, rec.Stage, rec.Node, rec.Agent, rec.Model, rec.Harness, rec.Executor, rec.StartKey,
		string(rec.State), rec.ExternalID, recovery, completion, ts(rec.StartedAt), rec.Outcome, rec.Note)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func encodeRecovery(recovery *runtimekit.RunRecovery) (string, error) {
	if recovery == nil {
		return "", nil
	}
	b, err := json.Marshal(recovery)
	if err != nil {
		return "", fmt.Errorf("encode run recovery: %w", err)
	}
	return string(b), nil
}

func (j *Journal) UpdateRun(ctx context.Context, id core.RunID, update runtimekit.RunUpdate) error {
	recovery, err := encodeRecovery(update.Recovery)
	if err != nil {
		return err
	}
	res, err := j.db.ExecContext(ctx, `UPDATE runs SET
		state = COALESCE(NULLIF(?, ''), state),
		external_id = COALESCE(NULLIF(?, ''), external_id),
		recovery_json = COALESCE(NULLIF(?, ''), recovery_json)
		WHERE run_id = ? AND state IN ('pending', 'running')`,
		string(update.State), update.ExternalID, recovery, string(id))
	return checkAffected(res, err)
}

func encodeCompletion(c *runtimekit.RunCompletion) (string, error) {
	if c == nil {
		return "", nil
	}
	b, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("encode run completion: %w", err)
	}
	return string(b), nil
}

// ClaimRunCompletion persists a pending completion if the run is still active and has none.
func (j *Journal) ClaimRunCompletion(ctx context.Context, id core.RunID, c runtimekit.RunCompletion) (bool, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return false, fmt.Errorf("encode run completion: %w", err)
	}
	res, err := j.db.ExecContext(ctx,
		`UPDATE runs SET completion_json = ? WHERE run_id = ? AND state IN ('pending', 'running') AND completion_json = ''`,
		string(raw), string(id))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 1 {
		return true, nil
	}
	var exists int
	if err := j.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM runs WHERE run_id = ?`, string(id)).Scan(&exists); err != nil {
		return false, err
	}
	if exists == 0 {
		return false, core.ErrNotFound
	}
	return false, nil
}

// UpdateRunCompletion replaces an already-claimed completion for id.
func (j *Journal) UpdateRunCompletion(ctx context.Context, id core.RunID, c runtimekit.RunCompletion) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("encode run completion: %w", err)
	}
	res, err := j.db.ExecContext(ctx,
		`UPDATE runs SET completion_json = ? WHERE run_id = ? AND completion_json != ''`,
		string(raw), string(id))
	return checkAffected(res, err)
}

// ClearRunCompletion deletes any pending completion for id.
func (j *Journal) ClearRunCompletion(ctx context.Context, id core.RunID) error {
	res, err := j.db.ExecContext(ctx, `UPDATE runs SET completion_json = '' WHERE run_id = ?`, string(id))
	return checkAffected(res, err)
}

// ListPendingCompletions returns runs that hold an unfinished RunCompletion, oldest first.
func (j *Journal) ListPendingCompletions(ctx context.Context) ([]runtimekit.RunRecord, error) {
	return j.queryRuns(ctx, `SELECT `+runCols+` FROM runs WHERE completion_json != '' ORDER BY started_at, rowid`)
}

// FinishRun records a terminal state, outcome, and finish time. It keeps the completion so that
// recovery can still tear down the run's executor and workspace; ClearRunCompletion drops it.
func (j *Journal) FinishRun(ctx context.Context, id core.RunID, st core.RunState, outcome, note string) error {
	res, err := j.db.ExecContext(ctx,
		`UPDATE runs SET state = ?, outcome = ?, note = ?, finished_at = ? WHERE run_id = ?`,
		string(st), outcome, note, ts(time.Now()), string(id))
	return checkAffected(res, err)
}

// RecordRunUsage stores parsed token and dollar usage for a run.
func (j *Journal) RecordRunUsage(ctx context.Context, id core.RunID, usage core.RunUsage) error {
	res, err := j.db.ExecContext(ctx,
		`UPDATE runs SET input_tokens = ?, output_tokens = ?, cache_tokens = ?, cost_usd = ? WHERE run_id = ?`,
		usage.InputTokens, usage.OutputTokens, usage.CacheTokens, usage.CostUSD, string(id))
	return checkAffected(res, err)
}

// ResetTaskLimits records a usage-window watermark for one task. TaskUsage ignores runs that
// started at or before the newest watermark, while the runs table keeps every run.
func (j *Journal) ResetTaskLimits(ctx context.Context, env string, task core.TaskRef, at time.Time, reason string) error {
	if task.ID == "" {
		return errors.New("task id must not be empty")
	}
	if at.IsZero() {
		at = time.Now()
	}
	_, err := j.db.ExecContext(ctx,
		`INSERT INTO task_limit_resets (tracker, task_id, environment, reset_at, reason) VALUES (?,?,?,?,?)`,
		task.Tracker, task.ID, env, ts(at), reason)
	if err != nil {
		return fmt.Errorf("record limit reset for %s:%s: %w", task.Tracker, task.ID, err)
	}
	return nil
}

// limitResetAt returns the newest reset watermark that applies to env and the task.
func (j *Journal) limitResetAt(ctx context.Context, env string, task core.TaskRef) (time.Time, error) {
	q := `SELECT reset_at FROM task_limit_resets WHERE tracker = ? AND task_id = ?`
	args := []any{task.Tracker, task.ID}
	if env != "" {
		q += ` AND (environment = ? OR environment = '')`
		args = append(args, env)
	}
	rows, err := j.db.QueryContext(ctx, q, args...)
	if err != nil {
		return time.Time{}, err
	}
	defer rows.Close()
	var out time.Time
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return time.Time{}, err
		}
		if at := parseTS(raw); at.After(out) {
			out = at
		}
	}
	return out, rows.Err()
}

func (j *Journal) Name() string { return adapter }

// TaskUsage aggregates run counts, fix rounds, tokens, and spend for one task from the runs table.
// FixRounds counts runs whose node is listed in fixNodes. Lost runs, such as a launch that failed
// before an agent started, keep their recorded usage but do not count as agent runs or fix rounds.
// A task limit reset moves the window: only runs that started after it are counted.
func (j *Journal) TaskUsage(ctx context.Context, env string, task core.TaskRef, fixNodes []string) (core.TaskUsage, error) {
	resetAt, err := j.limitResetAt(ctx, env, task)
	if err != nil {
		return core.TaskUsage{}, err
	}
	q := `SELECT state, node, input_tokens, output_tokens, cost_usd, started_at FROM runs WHERE tracker = ? AND task_id = ? AND state != 'cancelled'`
	args := []any{task.Tracker, task.ID}
	if env != "" {
		q += ` AND (environment = ? OR environment = '')`
		args = append(args, env)
	}
	rows, err := j.db.QueryContext(ctx, q, args...)
	if err != nil {
		return core.TaskUsage{}, err
	}
	defer rows.Close()
	var out core.TaskUsage
	for rows.Next() {
		var state, node, started string
		var inTok, outTok int64
		var cost float64
		if err := rows.Scan(&state, &node, &inTok, &outTok, &cost, &started); err != nil {
			return core.TaskUsage{}, err
		}
		if !resetAt.IsZero() && !parseTS(started).After(resetAt) {
			continue
		}
		if core.RunState(state) != core.RunStateLost {
			out.AgentRuns++
			if slices.Contains(fixNodes, node) {
				out.FixRounds++
			}
		}
		out.TokensIn += inTok
		out.TokensOut += outTok
		out.CostUSD += cost
	}
	return out, rows.Err()
}

const runCols = `run_id, factory, environment, tracker, task_id, stage, node, agent, model, harness, executor, start_key, state, external_id, recovery_json, completion_json, started_at, finished_at, outcome, note, input_tokens, output_tokens, cache_tokens, cost_usd`

type scanner interface{ Scan(...any) error }

func scanRun(s scanner) (runtimekit.RunRecord, error) {
	var r runtimekit.RunRecord
	var id, st, started, recovery, completion string
	var fin sql.NullString
	err := s.Scan(&id, &r.Factory, &r.Environment, &r.Tracker, &r.TaskID, &r.Stage, &r.Node, &r.Agent, &r.Model, &r.Harness, &r.Executor, &r.StartKey,
		&st, &r.ExternalID, &recovery, &completion, &started, &fin, &r.Outcome, &r.Note,
		&r.Usage.InputTokens, &r.Usage.OutputTokens, &r.Usage.CacheTokens, &r.Usage.CostUSD)
	if err != nil {
		return r, err
	}
	if recovery != "" {
		if err := json.Unmarshal([]byte(recovery), &r.Recovery); err != nil {
			return r, fmt.Errorf("decode recovery for run %s: %w", id, err)
		}
	}
	if completion != "" {
		if err := json.Unmarshal([]byte(completion), &r.Completion); err != nil {
			return r, fmt.Errorf("decode completion for run %s: %w", id, err)
		}
	}
	r.RunID, r.State, r.StartedAt = core.RunID(id), core.RunState(st), parseTS(started)
	if fin.Valid {
		r.FinishedAt = parseTS(fin.String)
	}
	return r, nil
}

// GetRun returns the run or core.ErrNotFound.
func (j *Journal) GetRun(ctx context.Context, id core.RunID) (runtimekit.RunRecord, error) {
	r, err := scanRun(j.db.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE run_id = ?`, string(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return runtimekit.RunRecord{}, core.ErrNotFound
	}
	return r, err
}

func (j *Journal) queryRuns(ctx context.Context, q string, args ...any) ([]runtimekit.RunRecord, error) {
	rows, err := j.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []runtimekit.RunRecord
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListRuns returns the most recent runs first; limit <= 0 means 100.
func (j *Journal) ListRuns(ctx context.Context, limit int) ([]runtimekit.RunRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	return j.queryRuns(ctx, `SELECT `+runCols+` FROM runs ORDER BY started_at DESC, rowid DESC LIMIT ?`, limit)
}

// ListActiveRuns returns pending and running runs, oldest first.
func (j *Journal) ListActiveRuns(ctx context.Context) ([]runtimekit.RunRecord, error) {
	return j.queryRuns(ctx, `SELECT `+runCols+` FROM runs WHERE state IN ('pending','running') ORDER BY started_at, rowid`)
}

// CountRuns counts the task's runs that were not cancelled, in total and per node.
func (j *Journal) CountRuns(ctx context.Context, task core.TaskRef) (runtimekit.RunCounts, error) {
	rows, err := j.db.QueryContext(ctx,
		`SELECT node, COUNT(*) FROM runs WHERE tracker = ? AND task_id = ? AND state != ? GROUP BY node`,
		task.Tracker, task.ID, string(core.RunStateCancelled))
	if err != nil {
		return runtimekit.RunCounts{}, err
	}
	defer rows.Close()
	c := runtimekit.RunCounts{ByNode: map[string]int{}}
	for rows.Next() {
		var node string
		var n int
		if err := rows.Scan(&node, &n); err != nil {
			return runtimekit.RunCounts{}, err
		}
		c.ByNode[node] = n
		c.Total += n
	}
	return c, rows.Err()
}
