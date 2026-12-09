// Package decisions provides an append-only SQLite core.Observer plugin that records
// redacted TickResult snapshots for SQL funnel analytics and offline workflow replay.
package decisions

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// Name is the registered observer adapter name.
const Name = "decisions"

const schema = `
CREATE TABLE IF NOT EXISTS decisions (
	seq          INTEGER PRIMARY KEY AUTOINCREMENT,
	at           TEXT NOT NULL,
	factory      TEXT NOT NULL DEFAULT '',
	environment  TEXT NOT NULL DEFAULT '',
	tracker      TEXT NOT NULL DEFAULT '',
	task_id      TEXT NOT NULL DEFAULT '',
	event_kind   TEXT NOT NULL,
	event_key    TEXT NOT NULL DEFAULT '',
	stage        TEXT NOT NULL DEFAULT '',
	matched      INTEGER NOT NULL DEFAULT 0,
	effects      INTEGER NOT NULL DEFAULT 0,
	applied      INTEGER NOT NULL DEFAULT 0,
	duration_ns  INTEGER NOT NULL DEFAULT 0,
	error        TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS decisions_at_idx ON decisions (at);
CREATE INDEX IF NOT EXISTS decisions_task_idx ON decisions (tracker, task_id, at);`

// Plugin registers the "decisions" observer adapter.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "observer-decisions" }

//go:embed doc.md
var docMD string

func (plugin) Register(r *core.Registry) error {
	r.RegisterObserver(Name, New)
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindObserver,
		Name:       Name,
		ConfigPath: "factory.yaml: observers",
		Summary:    "Records redacted live TickResult snapshots in SQLite for queries and offline replay.",
		Doc:        docMD,
	})
	core.ProvideSlot[observerkit.DecisionStoreOpener](r, observerkit.DecisionStoreSlot, Name, func(ctx context.Context, def core.Definition, path string) (observerkit.DecisionReader, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if path == "" {
			path = ResolvePath(def)
		}
		return OpenStore(path)
	})
	return nil
}

// Store is the SQLite-backed Observer and reader for decision records.
type Store struct {
	name string
	db   *sql.DB
	logf func(string, ...any)
}

var _ core.Observer = (*Store)(nil)

// DefaultPathFor returns the factory's StateDir decisions DB path when factoryName is valid,
// otherwise falling back to DefaultPath.
func DefaultPathFor(factoryName string) string {
	if factoryName != "" {
		if sd, err := statekit.NewStateDir(factoryName); err == nil {
			return sd.File("decisions.sqlite")
		}
	}
	return DefaultPath()
}

// DefaultPath is decisions.sqlite under $FACTORY_STATE, or under the temp dir when unset.
func DefaultPath() string {
	dir := os.Getenv("FACTORY_STATE")
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "decisions.sqlite")
}

// ResolvePath returns the configured decisions observer path from def, or DefaultPathFor(def.Factory.Name).
func ResolvePath(def core.Definition) string {
	specs, _ := observerkit.Observers(def.Factory) // a malformed section fails validation, not this lookup
	for _, obs := range specs {
		if obs.EffectiveAdapter() == Name {
			if p, ok := obs.Config["path"].(string); ok && p != "" {
				return p
			}
		}
	}
	return DefaultPathFor(def.Factory.Name)
}

// New builds a decisions Observer from cfg["path"], else DefaultPathFor(cfg["factory"]).
func New(name string, cfg map[string]any) (core.Observer, error) {
	path, _ := cfg["path"].(string)
	if path == "" {
		factoryName, _ := cfg["factory"].(string)
		path = DefaultPathFor(factoryName)
	}
	st, err := OpenStore(path)
	if err != nil {
		return nil, err
	}
	if name != "" {
		st.name = name
	}
	return st, nil
}

// OpenStore opens or creates the append-only decisions SQLite database at path.
func OpenStore(path string) (*Store, error) {
	if path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, fmt.Errorf("create decisions dir: %w", err)
		}
	}
	dsn := path
	if path != ":memory:" {
		dsn = "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("init decisions store %s: %w", path, err)
	}
	return &Store{name: Name, db: db, logf: log.Printf}, nil
}

func (s *Store) Name() string { return s.name }

// StartTick returns a completion callback that persists one redacted decision record for each live tick.
func (s *Store) StartTick(ctx context.Context, _ core.TickObservation) (context.Context, func(core.TickObservation)) {
	return ctx, func(obs core.TickObservation) {
		s.recordTick(ctx, obs)
	}
}

func (s *Store) recordTick(ctx context.Context, obs core.TickObservation) {
	if obs.DryRun || obs.Result == nil {
		return
	}
	at := obs.At
	if at.IsZero() {
		at = time.Now().UTC()
	}
	rec := observerkit.DecisionRecord{
		At:          at.UTC(),
		Factory:     obs.Factory,
		Environment: obs.Environment,
		Task:        obs.Task,
		Event:       obs.Result.Event,
		Facts:       obs.Result.Facts,
		Effects:     obs.Result.Effects,
		Traces:      obs.Result.Traces,
		Applied:     obs.Applied,
		DurationNS:  obs.Duration.Nanoseconds(),
		Err:         obs.Err,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		if s.logf != nil {
			s.logf("decisions: encode tick %s: %v", obs.EventKey, err)
		}
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	safe := redact.String(string(raw))
	if _, err := s.db.ExecContext(writeCtx, `INSERT INTO decisions
		(at, factory, environment, tracker, task_id, event_kind, event_key, stage, matched, effects, applied, duration_ns, error, payload_json)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		at.UTC().Format(time.RFC3339Nano),
		obs.Factory,
		obs.Environment,
		obs.Task.Tracker,
		obs.Task.ID,
		obs.EventKind,
		obs.EventKey,
		obs.Stage,
		obs.MatchedRules,
		obs.Effects,
		obs.Applied,
		obs.Duration.Nanoseconds(),
		redact.String(obs.Err),
		safe,
	); err != nil && s.logf != nil {
		s.logf("decisions: write tick %s: %v", obs.EventKey, err)
	}
}

func (s *Store) ObserveEffect(context.Context, core.EffectObservation)                   {}
func (s *Store) ObserveStageTransition(context.Context, core.StageTransitionObservation) {}
func (s *Store) StartRun(ctx context.Context, _ core.RunStartObservation) (context.Context, map[string]string, func(core.RunEndObservation)) {
	return ctx, nil, func(core.RunEndObservation) {}
}

func (s *Store) Close(context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// List returns stored DecisionRecords in ascending sequence order, optionally filtered by since and limit.
func (s *Store) List(ctx context.Context, since time.Time, limit int) ([]observerkit.DecisionRecord, error) {
	query := `SELECT seq, payload_json FROM decisions`
	var args []any
	if !since.IsZero() {
		query += ` WHERE at >= ?`
		args = append(args, since.UTC().Format(time.RFC3339Nano))
	}
	query += ` ORDER BY seq ASC`
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []observerkit.DecisionRecord
	for rows.Next() {
		var seq int64
		var payload string
		if err := rows.Scan(&seq, &payload); err != nil {
			return nil, err
		}
		var rec observerkit.DecisionRecord
		if err := json.Unmarshal([]byte(payload), &rec); err != nil {
			return nil, fmt.Errorf("decode decision %d: %w", seq, err)
		}
		rec.Seq = seq
		out = append(out, rec)
	}
	return out, rows.Err()
}
