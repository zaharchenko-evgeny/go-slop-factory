package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

const schema = `
CREATE TABLE IF NOT EXISTS runs (
	run_id      TEXT PRIMARY KEY,
	factory     TEXT NOT NULL DEFAULT '',
	environment TEXT NOT NULL DEFAULT '',
	tracker     TEXT NOT NULL DEFAULT '',
	task_id     TEXT NOT NULL DEFAULT '',
	stage       TEXT NOT NULL DEFAULT '',
	node        TEXT NOT NULL DEFAULT '',
	agent       TEXT NOT NULL DEFAULT '',
	model       TEXT NOT NULL DEFAULT '',
	harness     TEXT NOT NULL DEFAULT '',
	executor    TEXT NOT NULL DEFAULT '',
	state       TEXT NOT NULL,
	external_id TEXT NOT NULL DEFAULT '',
	started_at  TEXT NOT NULL,
	finished_at TEXT,
	outcome     TEXT NOT NULL DEFAULT '',
	note        TEXT NOT NULL DEFAULT '',
	input_tokens  INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cache_tokens  INTEGER NOT NULL DEFAULT 0,
	cost_usd      REAL NOT NULL DEFAULT 0
);
DROP INDEX IF EXISTS runs_one_active_per_task;
CREATE UNIQUE INDEX IF NOT EXISTS runs_one_active_per_task_node
	ON runs (tracker, task_id, node) WHERE state IN ('pending', 'running');
CREATE TABLE IF NOT EXISTS inbox (
	event_key   TEXT PRIMARY KEY,
	kind        TEXT NOT NULL,
	task_ref    TEXT NOT NULL DEFAULT '',
	accepted_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS outbox (
	effect_key   TEXT PRIMARY KEY,
	kind         TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	created_at   TEXT NOT NULL,
	applied_at   TEXT
);`

// Journal is the durable SQLite journal (runs, inbox, outbox).
type Journal struct{ db *sql.DB }

var (
	_ core.Journal          = (*Journal)(nil)
	_ core.UsageRecorder    = (*Journal)(nil)
	_ core.RunStatsProvider = (*Journal)(nil)
)

// openJournal opens or creates the journal at path (WAL mode, 5s busy timeout).
func openJournal(path string) (*Journal, error) {
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // serialise writers inside the process
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init journal %s: %w", path, err)
	}
	if err := migrateRunsTable(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate journal %s: %w", path, err)
	}
	return &Journal{db: db}, nil
}

// migrateRunsTable adds newer metadata columns to pre-existing journal databases.
func migrateRunsTable(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(runs)`)
	if err != nil {
		return err
	}
	existing := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		existing[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, col := range []string{"stage", "agent", "model", "harness"} {
		if existing[col] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE runs ADD COLUMN ` + col + ` TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	for _, col := range []struct{ name, ddl string }{
		{"input_tokens", "INTEGER NOT NULL DEFAULT 0"},
		{"output_tokens", "INTEGER NOT NULL DEFAULT 0"},
		{"cache_tokens", "INTEGER NOT NULL DEFAULT 0"},
		{"cost_usd", "REAL NOT NULL DEFAULT 0"},
	} {
		if existing[col.name] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE runs ADD COLUMN ` + col.name + ` ` + col.ddl); err != nil {
			return err
		}
	}
	return nil
}

func (j *Journal) Close() error { return j.db.Close() }

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTS(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// ClaimRun inserts rec unless its (task, node) already has an active run (or the run id exists).
// It reports whether the claim succeeded.
func (j *Journal) ClaimRun(ctx context.Context, rec core.RunRecord) (bool, error) {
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
	res, err := j.db.ExecContext(ctx, `INSERT INTO runs
		(run_id, factory, environment, tracker, task_id, stage, node, agent, model, harness, executor, state, external_id, started_at, outcome, note)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		string(rec.RunID), rec.Factory, rec.Environment, rec.Tracker, rec.TaskID, rec.Stage, rec.Node, rec.Agent, rec.Model, rec.Harness, rec.Executor,
		string(rec.State), rec.ExternalID, ts(rec.StartedAt), rec.Outcome, rec.Note)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// UpdateRunState sets the state, and the external id when non-empty.
func (j *Journal) UpdateRunState(ctx context.Context, id core.RunID, st core.RunState, externalID string) error {
	res, err := j.db.ExecContext(ctx,
		`UPDATE runs SET state = ?, external_id = CASE WHEN ? = '' THEN external_id ELSE ? END WHERE run_id = ?`,
		string(st), externalID, externalID, string(id))
	return checkAffected(res, err)
}

// FinishRun records a terminal state, outcome, and finish time.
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

func (j *Journal) Name() string { return adapter }

// TaskUsage aggregates run counts, fix rounds, tokens, and spend for one task from the runs table.
// FixRounds counts runs of the fix node only (not merge-conflict update runs on changes-requested).
func (j *Journal) TaskUsage(ctx context.Context, env string, task core.TaskRef) (core.TaskUsage, error) {
	q := `SELECT node, input_tokens, output_tokens, cost_usd FROM runs WHERE tracker = ? AND task_id = ? AND state != 'cancelled'`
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
		var node string
		var inTok, outTok int64
		var cost float64
		if err := rows.Scan(&node, &inTok, &outTok, &cost); err != nil {
			return core.TaskUsage{}, err
		}
		out.AgentRuns++
		if node == "fix" {
			out.FixRounds++
		}
		out.TokensIn += inTok
		out.TokensOut += outTok
		out.CostUSD += cost
	}
	return out, rows.Err()
}

func checkAffected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return core.ErrNotFound
	}
	return nil
}

const runCols = `run_id, factory, environment, tracker, task_id, stage, node, agent, model, harness, executor, state, external_id, started_at, finished_at, outcome, note, input_tokens, output_tokens, cache_tokens, cost_usd`

type scanner interface{ Scan(...any) error }

func scanRun(s scanner) (core.RunRecord, error) {
	var r core.RunRecord
	var id, st, started string
	var fin sql.NullString
	err := s.Scan(&id, &r.Factory, &r.Environment, &r.Tracker, &r.TaskID, &r.Stage, &r.Node, &r.Agent, &r.Model, &r.Harness, &r.Executor,
		&st, &r.ExternalID, &started, &fin, &r.Outcome, &r.Note,
		&r.Usage.InputTokens, &r.Usage.OutputTokens, &r.Usage.CacheTokens, &r.Usage.CostUSD)
	if err != nil {
		return r, err
	}
	r.RunID, r.State, r.StartedAt = core.RunID(id), core.RunState(st), parseTS(started)
	if fin.Valid {
		r.FinishedAt = parseTS(fin.String)
	}
	return r, nil
}

// GetRun returns the run or core.ErrNotFound.
func (j *Journal) GetRun(ctx context.Context, id core.RunID) (core.RunRecord, error) {
	r, err := scanRun(j.db.QueryRowContext(ctx, `SELECT `+runCols+` FROM runs WHERE run_id = ?`, string(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return core.RunRecord{}, core.ErrNotFound
	}
	return r, err
}

func (j *Journal) queryRuns(ctx context.Context, q string, args ...any) ([]core.RunRecord, error) {
	rows, err := j.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.RunRecord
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
func (j *Journal) ListRuns(ctx context.Context, limit int) ([]core.RunRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	return j.queryRuns(ctx, `SELECT `+runCols+` FROM runs ORDER BY started_at DESC, rowid DESC LIMIT ?`, limit)
}

// ListActiveRuns returns pending and running runs, oldest first.
func (j *Journal) ListActiveRuns(ctx context.Context) ([]core.RunRecord, error) {
	return j.queryRuns(ctx, `SELECT `+runCols+` FROM runs WHERE state IN ('pending','running') ORDER BY started_at, rowid`)
}

// AcceptEvent records the event; it returns false when the key was seen before.
func (j *Journal) AcceptEvent(ctx context.Context, ev core.Event) (bool, error) {
	if ev.Key == "" {
		return false, errors.New("event key must not be empty")
	}
	res, err := j.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO inbox (event_key, kind, task_ref, accepted_at) VALUES (?,?,?,?)`,
		ev.Key, ev.Kind, ev.Task.String(), ts(time.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// RecordPending stores effects durably before they are applied; known keys are left untouched.
func (j *Journal) RecordPending(ctx context.Context, effects []core.Effect) error {
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := ts(time.Now())
	for _, e := range effects {
		if e.Key == "" {
			return errors.New("effect key must not be empty")
		}
		payload, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO outbox (effect_key, kind, payload_json, created_at) VALUES (?,?,?,?)`,
			e.Key, e.Kind, string(payload), now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MarkApplied marks the effect as applied (idempotent).
func (j *Journal) MarkApplied(ctx context.Context, effectKey string) error {
	_, err := j.db.ExecContext(ctx,
		`UPDATE outbox SET applied_at = ? WHERE effect_key = ? AND applied_at IS NULL`, ts(time.Now()), effectKey)
	return err
}

// PendingEffects returns unapplied effects in recording order.
func (j *Journal) PendingEffects(ctx context.Context) ([]core.Effect, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT payload_json FROM outbox WHERE applied_at IS NULL ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []core.Effect
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		var e core.Effect
		if err := json.Unmarshal([]byte(p), &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
