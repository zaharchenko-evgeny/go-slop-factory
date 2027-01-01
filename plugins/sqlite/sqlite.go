// Package sqlite is a local tracker backed by a SQLite database file (cfg.Path).
package sqlite

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const adapter = "sqlite"

type plugin struct{}

// Plugin registers the "sqlite" tracker adapter.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "tracker-sqlite" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterTracker(adapter, func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		cfg, err := trackerkit.ParseConfig(pc)
		if err != nil {
			return nil, fmt.Errorf("tracker %q config: %w", name, err)
		}
		return New(name, cfg)
	})
	r.RegisterJournal(adapter, func(_ string, cfg core.JournalConfig) (core.DeliveryJournal, error) {
		return openJournal(cfg.Path)
	})
	core.RegisterEventProducer(r, adapter, func(def core.Definition, envName string, _ map[string]any) []string {
		if trackerkit.EnvTrackerAdapter(def, envName) == adapter {
			return trackerkit.PollEventKinds()
		}
		return nil
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindTracker, Name: adapter,
		Summary: "Offline tracker in one SQLite file (default)", ConfigPath: "factory.yaml: trackers.<name>", Doc: trackerDoc})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindJournal, Name: adapter,
		Summary: "Durable SQLite journal (local surface default)", ConfigPath: "factory.yaml: surfaces.<name>.journal", Doc: journalDoc})
	r.RegisterRunStats(adapter, func(_ string, cfg core.RunStatsConfig) (core.RunStatsProvider, error) {
		if cfg.Path == "" {
			return nil, fmt.Errorf("run_stats %q: sqlite provider requires path", adapter)
		}
		return openJournal(cfg.Path)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindRunStats, Name: adapter,
		Summary: "Reads cumulative task usage and spend from the local SQLite journal", ConfigPath: "factory.yaml: surfaces.<name>.run_stats", Doc: runStatsDoc})
	return nil
}

var (
	//go:embed doc_tracker.md
	trackerDoc string
	//go:embed doc_journal.md
	journalDoc string
	//go:embed doc_run_stats.md
	runStatsDoc string
)

// New opens (creating if needed) the database at cfg.Path.
func New(name string, cfg trackerkit.Config) (core.Tracker, error) {
	if cfg.Path == "" {
		return nil, fmt.Errorf("tracker %q: sqlite adapter requires path", name)
	}
	s, err := openStore(context.Background(), cfg.Path)
	if err != nil {
		return nil, err
	}
	return trackerkit.NewBase(name, cfg, s), nil
}

type store struct {
	db   *sql.DB
	path string
}

func openStore(ctx context.Context, path string) (*store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &store{db: db, path: path}
	if err := s.initWAL(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("init tracker %s: %w", path, err)
	}
	if err := s.Init(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("init tracker %s: %w", path, err)
	}
	return s, nil
}

func (s *store) initWAL(ctx context.Context) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return enableWAL(ctx, conn)
}

// Close closes the database; Engine.Close reaches it through trackerkit.Base.Close.
func (s *store) Close() error { return s.db.Close() }

func (s *store) Init(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS tasks (
		id TEXT PRIMARY KEY,
		updated_at TEXT NOT NULL DEFAULT '',
		data TEXT NOT NULL)`)
	return err
}

func (s *store) Lock(ctx context.Context) (func(), error) {
	return trackerkit.LockDir(ctx, filepath.Dir(s.path))
}

func (s *store) URL(id string) string { return "sqlite:" + s.path + "#" + id }

func (s *store) Load(ctx context.Context, id string) (*trackerkit.Task, error) {
	var data string
	err := s.db.QueryRowContext(ctx, `SELECT data FROM tasks WHERE id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, trackerkit.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return decode(data)
}

func decode(data string) (*trackerkit.Task, error) {
	var t trackerkit.Task
	if err := json.Unmarshal([]byte(data), &t); err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *store) Save(ctx context.Context, t *trackerkit.Task) error {
	if t.ID == "" {
		return errors.New("task id is empty")
	}
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO tasks (id, updated_at, data) VALUES (?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET updated_at = excluded.updated_at, data = excluded.data`,
		t.ID, t.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000000000Z"), string(data))
	return err
}

func (s *store) All(ctx context.Context) ([]*trackerkit.Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data FROM tasks ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*trackerkit.Task
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		t, err := decode(data)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
