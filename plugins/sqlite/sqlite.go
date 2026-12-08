// Package sqlite is a local tracker backed by a SQLite database file (cfg.Path).
package sqlite

import (
	"database/sql"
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
	r.RegisterTracker(adapter, func(name string, cfg core.TrackerConfig) (core.Tracker, error) {
		return New(name, cfg)
	})
	r.RegisterJournal(adapter, func(_ string, cfg core.JournalConfig) (core.Journal, error) {
		return openJournal(cfg.Path)
	})
	r.RegisterRunStats(adapter, func(_ string, cfg core.RunStatsConfig) (core.RunStatsProvider, error) {
		if cfg.Path == "" {
			return nil, fmt.Errorf("run_stats %q: sqlite provider requires path", adapter)
		}
		return openJournal(cfg.Path)
	})
	return nil
}

// New opens (creating if needed) the database at cfg.Path.
func New(name string, cfg core.TrackerConfig) (core.Tracker, error) {
	if cfg.Path == "" {
		return nil, fmt.Errorf("tracker %q: sqlite adapter requires path", name)
	}
	s, err := openStore(cfg.Path)
	if err != nil {
		return nil, err
	}
	return trackerkit.NewBase(name, cfg, s), nil
}

type store struct {
	db   *sql.DB
	path string
}

func openStore(path string) (*store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &store{db: db, path: path}
	if err := s.Init(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *store) Init() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS tasks (
		id TEXT PRIMARY KEY,
		updated_at TEXT NOT NULL DEFAULT '',
		data TEXT NOT NULL)`)
	return err
}

func (s *store) URL(id string) string { return "sqlite:" + s.path + "#" + id }

func (s *store) Load(id string) (*trackerkit.Task, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM tasks WHERE id = ?`, id).Scan(&data)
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

func (s *store) Save(t *trackerkit.Task) error {
	if t.ID == "" {
		return errors.New("task id is empty")
	}
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO tasks (id, updated_at, data) VALUES (?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET updated_at = excluded.updated_at, data = excluded.data`,
		t.ID, t.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000000000Z"), string(data))
	return err
}

func (s *store) All() ([]*trackerkit.Task, error) {
	rows, err := s.db.Query(`SELECT data FROM tasks ORDER BY id`)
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
