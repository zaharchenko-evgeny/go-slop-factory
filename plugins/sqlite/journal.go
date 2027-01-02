package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	msqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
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
	version     TEXT NOT NULL DEFAULT '',
	start_key   TEXT NOT NULL DEFAULT '',
	state       TEXT NOT NULL,
	external_id TEXT NOT NULL DEFAULT '',
	session_id  TEXT NOT NULL DEFAULT '',
	branch      TEXT NOT NULL DEFAULT '',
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
DROP INDEX IF EXISTS runs_one_active_per_task_node;
CREATE UNIQUE INDEX IF NOT EXISTS runs_one_active_per_task_node
	ON runs (tracker, task_id, node) WHERE state IN ('pending', 'running') AND task_id != '';
CREATE INDEX IF NOT EXISTS runs_task ON runs (tracker, task_id);
CREATE UNIQUE INDEX IF NOT EXISTS runs_one_run_per_start_key
	ON runs (start_key) WHERE start_key != '' AND state NOT IN ('cancelled', 'lost');
DROP INDEX IF EXISTS runs_pending_completion;
CREATE TABLE IF NOT EXISTS events (
	event_key    TEXT PRIMARY KEY,
	kind         TEXT NOT NULL,
	task_ref     TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '',
	state        TEXT NOT NULL DEFAULT 'pending',
	attempts     INTEGER NOT NULL DEFAULT 0,
	last_error   TEXT NOT NULL DEFAULT '',
	accepted_at  TEXT NOT NULL,
	settled_at   TEXT
);
CREATE INDEX IF NOT EXISTS events_pending ON events (state) WHERE state = 'pending';
CREATE TABLE IF NOT EXISTS applied_effects (
	event_key  TEXT NOT NULL,
	effect_key TEXT NOT NULL,
	applied_at TEXT NOT NULL,
	PRIMARY KEY (event_key, effect_key)
);
CREATE TABLE IF NOT EXISTS decisions (
	event_key    TEXT NOT NULL,
	tick_key     TEXT NOT NULL,
	effects_json TEXT NOT NULL,
	decided_at   TEXT NOT NULL,
	PRIMARY KEY (event_key, tick_key)
);
CREATE TABLE IF NOT EXISTS task_limit_resets (
	tracker     TEXT NOT NULL,
	task_id     TEXT NOT NULL,
	environment TEXT NOT NULL DEFAULT '',
	reset_at    TEXT NOT NULL,
	reason      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS task_limit_resets_task ON task_limit_resets (tracker, task_id);
CREATE TABLE IF NOT EXISTS stage_entries (
	environment TEXT NOT NULL DEFAULT '',
	tracker     TEXT NOT NULL DEFAULT '',
	task_id     TEXT NOT NULL DEFAULT '',
	entries     INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (environment, tracker, task_id)
);`

// Event states in the events table.
const (
	eventPending = "pending"
	eventDone    = "done"
	eventDead    = "dead"
)

// migrateLegacy carries the keys of the old inbox table over as completed events, so they stay
// deduplicated, and drops the inbox and outbox tables. Old outbox rows name no delivery or tick,
// so nothing can resume them.
const migrateLegacy = `
INSERT OR IGNORE INTO events (event_key, kind, task_ref, state, accepted_at, settled_at)
	SELECT event_key, kind, task_ref, 'done', accepted_at, accepted_at FROM inbox;
DROP TABLE inbox;`

// Journal is the durable SQLite journal (runs, events, stored decisions, applied effects).
type Journal struct{ db *sql.DB }

var (
	_ core.DeliveryJournal     = (*Journal)(nil)
	_ runtimekit.RunStore      = (*Journal)(nil)
	_ runtimekit.UsageRecorder = (*Journal)(nil)
	_ core.RunStatsProvider    = (*Journal)(nil)
	_ core.LimitResetter       = (*Journal)(nil)
)

// openJournal opens or creates the journal at path (WAL mode, 5s busy timeout).
func openJournal(path string) (*Journal, error) {
	// journal_mode is persistent: initSchema sets it once rather than on every connect.
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // serialise writers inside the process
	if err := initSchema(context.Background(), db); err != nil {
		db.Close()
		return nil, fmt.Errorf("init journal %s: %w", path, err)
	}
	return &Journal{db: db}, nil
}

// schemaCurrent reads whether the journal is in WAL mode with every current table, column, and
// index and none of the legacy ones; then opening it writes nothing.
const schemaCurrent = `SELECT
	(SELECT journal_mode FROM pragma_journal_mode) = 'wal'
	AND (SELECT COUNT(*) FROM sqlite_master WHERE
		type = 'table' AND name IN ('runs', 'events', 'applied_effects', 'decisions', 'task_limit_resets', 'stage_entries') OR
		type = 'index' AND name IN ('runs_one_active_per_task_node', 'runs_task', 'runs_one_run_per_start_key', 'events_pending', 'task_limit_resets_task')) = 11
	AND (SELECT COUNT(*) FROM pragma_table_info('runs') WHERE name IN ('start_key', 'stage', 'agent', 'model', 'harness', 'input_tokens', 'output_tokens', 'cache_tokens', 'cost_usd', 'session_id', 'branch', 'version')) = 12
	AND NOT EXISTS (SELECT 1 FROM sqlite_master WHERE name IN ('runs_one_active_per_task', 'runs_pending_completion', 'inbox', 'outbox'))`

// initSchema creates or migrates the schema and switches to WAL unless both are current. It runs
// in one BEGIN IMMEDIATE transaction, which waits out a concurrent opener through the busy timeout;
// a deferred transaction that upgrades to a write would fail at once with SQLITE_BUSY.
func initSchema(ctx context.Context, db *sql.DB) error {
	var current bool
	if err := db.QueryRowContext(ctx, schemaCurrent).Scan(&current); err != nil || current {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	if err := migrate(ctx, conn); err != nil {
		_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	return enableWAL(ctx, conn)
}

// enableWAL switches the database to WAL once; journal_mode persists in the file, so a DSN pragma
// that sets it on every connect is not needed. The switch takes an exclusive lock without the busy
// handler, so it retries SQLITE_BUSY for up to 5s.
func enableWAL(ctx context.Context, conn *sql.Conn) error {
	for deadline := time.Now().Add(5 * time.Second); ; {
		var mode string
		err := conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode)
		if err == nil && mode == "wal" {
			return nil
		}
		if err == nil {
			_, err = conn.ExecContext(ctx, `PRAGMA journal_mode = WAL`)
		}
		var se *msqlite.Error
		if err == nil || !errors.As(err, &se) || se.Code()&0xff != sqlite3.SQLITE_BUSY || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func migrate(ctx context.Context, conn *sql.Conn) error {
	var hasRuns int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'runs'`).Scan(&hasRuns); err != nil {
		return err
	}
	if hasRuns > 0 {
		rows, err := conn.QueryContext(ctx, `PRAGMA table_info(runs)`)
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
		for _, col := range []struct{ name, ddl string }{
			{"start_key", "TEXT NOT NULL DEFAULT ''"},
			{"stage", "TEXT NOT NULL DEFAULT ''"},
			{"agent", "TEXT NOT NULL DEFAULT ''"},
			{"model", "TEXT NOT NULL DEFAULT ''"},
			{"harness", "TEXT NOT NULL DEFAULT ''"},
			{"session_id", "TEXT NOT NULL DEFAULT ''"},
			{"branch", "TEXT NOT NULL DEFAULT ''"},
			{"version", "TEXT NOT NULL DEFAULT ''"},
			{"input_tokens", "INTEGER NOT NULL DEFAULT 0"},
			{"output_tokens", "INTEGER NOT NULL DEFAULT 0"},
			{"cache_tokens", "INTEGER NOT NULL DEFAULT 0"},
			{"cost_usd", "REAL NOT NULL DEFAULT 0"},
		} {
			if existing[col.name] {
				continue
			}
			if _, err := conn.ExecContext(ctx, `ALTER TABLE runs ADD COLUMN `+col.name+` `+col.ddl); err != nil {
				return fmt.Errorf("add runs.%s: %w", col.name, err)
			}
		}
		// A journal written before session_id kept the session in recovery_json; the column stays, unread.
		if existing["recovery_json"] && !existing["session_id"] {
			if _, err := conn.ExecContext(ctx, `UPDATE runs SET
				session_id = COALESCE(json_extract(recovery_json, '$.session_id'), ''),
				branch = COALESCE(json_extract(recovery_json, '$.branch'), '')
				WHERE recovery_json != '' AND json_valid(recovery_json)`); err != nil {
				return fmt.Errorf("copy runs.recovery_json: %w", err)
			}
		}
	}
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return err
	}
	var legacy int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'inbox'`).Scan(&legacy); err != nil {
		return err
	}
	if legacy > 0 {
		if _, err := conn.ExecContext(ctx, migrateLegacy); err != nil {
			return fmt.Errorf("migrate inbox: %w", err)
		}
	}
	_, err := conn.ExecContext(ctx, `DROP TABLE IF EXISTS outbox`)
	return err
}

func (j *Journal) Close() error { return j.db.Close() }

// Durable is true: the journal lives in a file.
func (j *Journal) Durable() bool { return true }

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTS(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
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

// AcceptEvent stores d as pending; it returns false when the key was accepted before.
func (j *Journal) AcceptEvent(ctx context.Context, d core.Delivery) (bool, error) {
	if d.Event.Key == "" {
		return false, errors.New("event key must not be empty")
	}
	payload, err := json.Marshal(d)
	if err != nil {
		return false, err
	}
	res, err := j.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO events (event_key, kind, task_ref, payload_json, accepted_at) VALUES (?,?,?,?,?)`,
		d.Event.Key, d.Event.Kind, d.Event.Task.String(), string(payload), ts(time.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// CompleteEvent marks the event done and deletes its stored decisions.
func (j *Journal) CompleteEvent(ctx context.Context, key string) error {
	return j.inTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE events SET state = ?, settled_at = ? WHERE event_key = ?`,
			eventDone, ts(time.Now()), key)
		if err := checkAffected(res, err); err != nil {
			return err
		}
		return deleteDecisions(ctx, tx, key)
	})
}

// ForgetEvent deletes the event with its stored decisions and the record of its applied effects.
func (j *Journal) ForgetEvent(ctx context.Context, key string) error {
	return j.inTx(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"events", "decisions", "applied_effects"} {
			if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE event_key = ?`, key); err != nil {
				return err
			}
		}
		return nil
	})
}

// FailEvent counts a failed attempt of a pending event and retires it at maxAttempts, deleting
// its stored decisions.
func (j *Journal) FailEvent(ctx context.Context, key, reason string, maxAttempts int) (retired bool, err error) {
	err = j.inTx(ctx, func(tx *sql.Tx) error {
		var state string
		err := tx.QueryRowContext(ctx, `UPDATE events
		SET attempts = attempts + 1, last_error = ?,
			state = CASE WHEN attempts + 1 >= ? THEN ? ELSE state END,
			settled_at = CASE WHEN attempts + 1 >= ? THEN ? ELSE settled_at END
		WHERE event_key = ? AND state = ? RETURNING state`,
			reason, maxAttempts, eventDead, maxAttempts, ts(time.Now()), key, eventPending).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			return core.ErrNotFound
		}
		if err != nil || state != eventDead {
			return err
		}
		retired = true
		return deleteDecisions(ctx, tx, key)
	})
	return retired && err == nil, err
}

func (j *Journal) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func deleteDecisions(ctx context.Context, tx *sql.Tx, key string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM decisions WHERE event_key = ?`, key)
	return err
}

// PendingEvents returns events that are neither done nor dead, in acceptance order.
func (j *Journal) PendingEvents(ctx context.Context) ([]core.Delivery, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT payload_json FROM events WHERE state = ? ORDER BY rowid`, eventPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []core.Delivery{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		var d core.Delivery
		if err := json.Unmarshal([]byte(p), &d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// EffectApplied reports whether effectKey was applied for eventKey.
func (j *Journal) EffectApplied(ctx context.Context, eventKey, effectKey string) (bool, error) {
	var one int
	err := j.db.QueryRowContext(ctx, `SELECT 1 FROM applied_effects WHERE event_key = ? AND effect_key = ?`,
		eventKey, effectKey).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// MarkEffectApplied records effectKey as applied for eventKey (idempotent).
func (j *Journal) MarkEffectApplied(ctx context.Context, eventKey, effectKey string) error {
	_, err := j.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO applied_effects (event_key, effect_key, applied_at) VALUES (?,?,?)`,
		eventKey, effectKey, ts(time.Now()))
	return err
}

// Decision returns the effects stored for tick of the event root.
func (j *Journal) Decision(ctx context.Context, root, tick string) ([]core.Effect, bool, error) {
	var raw string
	err := j.db.QueryRowContext(ctx, `SELECT effects_json FROM decisions WHERE event_key = ? AND tick_key = ?`,
		root, tick).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var effs []core.Effect
	if err := json.Unmarshal([]byte(raw), &effs); err != nil {
		return nil, false, fmt.Errorf("decode decision %s/%s: %w", root, tick, err)
	}
	return effs, true, nil
}

// StoreDecision replaces the effects stored for tick of the event root; no effects deletes them.
func (j *Journal) StoreDecision(ctx context.Context, root, tick string, effects []core.Effect) error {
	if len(effects) == 0 {
		_, err := j.db.ExecContext(ctx, `DELETE FROM decisions WHERE event_key = ? AND tick_key = ?`, root, tick)
		return err
	}
	raw, err := json.Marshal(effects)
	if err != nil {
		return err
	}
	_, err = j.db.ExecContext(ctx,
		`INSERT OR REPLACE INTO decisions (event_key, tick_key, effects_json, decided_at) VALUES (?,?,?,?)`,
		root, tick, string(raw), ts(time.Now()))
	return err
}
