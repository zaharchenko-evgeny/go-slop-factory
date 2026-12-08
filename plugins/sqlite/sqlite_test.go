package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit/kittest"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestConformance(t *testing.T) {
	kittest.Run(t, func(t *testing.T) kittest.Harness {
		cfg := kittest.Config()
		cfg.Adapter = adapter
		cfg.Path = filepath.Join(t.TempDir(), "sub", "tasks.db")
		s, err := openStore(cfg.Path)
		must(t, err)
		t.Cleanup(func() { s.db.Close() })
		return kittest.Harness{
			Tracker: trackerkit.NewBase("t", cfg, s),
			Put:     func(tk *trackerkit.Task) { must(t, s.Save(tk)) },
			Edit: func(id string, fn func(*trackerkit.Task)) {
				tk, err := s.Load(id)
				must(t, err)
				fn(tk)
				must(t, s.Save(tk))
			},
		}
	})
}

func TestPluginRegistersAndPersistsAcrossReopen(t *testing.T) {
	r := core.NewRegistry()
	must(t, r.Register(Plugin()))
	dbPath := filepath.Join(t.TempDir(), "t.db")
	cfg := core.ProviderConfig{Adapter: "sqlite", Config: map[string]any{"path": dbPath}}
	ctx := context.Background()

	s, err := openStore(dbPath)
	must(t, err)
	must(t, s.Save(&trackerkit.Task{ID: "S-1", Title: "persist me", Stage: "todo"}))
	must(t, s.db.Close())

	tr, err := r.NewTracker("lite", cfg)
	must(t, err)
	f, err := tr.ReadTask(ctx, core.TaskRef{ID: "S-1"})
	must(t, err)
	if f.Title != "persist me" || f.Tracker != "lite" {
		t.Fatalf("facts: %+v", f)
	}
	if _, err := r.NewTracker("x", core.ProviderConfig{Adapter: "sqlite"}); err == nil {
		t.Fatal("path is required")
	}
}

func TestCreateTaskOnFreshDatabasePersistsAcrossReopen(t *testing.T) {
	r := core.NewRegistry()
	must(t, r.Register(Plugin()))
	dbPath := filepath.Join(t.TempDir(), ".factory", "tasks.sqlite")
	cfg := core.ProviderConfig{Adapter: "sqlite", Config: map[string]any{"path": dbPath}}
	ctx := context.Background()
	tr, err := r.NewTracker("local", cfg)
	must(t, err)
	c, ok := tr.(core.TaskCreator)
	if !ok {
		t.Fatal("sqlite tracker does not implement core.TaskCreator")
	}
	if _, err := c.CreateTask(ctx, core.NewTaskSpec{}); err == nil {
		t.Fatal("expected error for empty title")
	}
	ref, err := c.CreateTask(ctx, core.NewTaskSpec{Title: "root", Stage: "todo", Labels: []string{"bug"}, Fields: map[string]string{"Area": "core"}})
	must(t, err)
	if ref != (core.TaskRef{Tracker: "local", ID: "T-1"}) {
		t.Fatalf("ref = %+v", ref)
	}

	reopened, err := r.NewTracker("local", cfg)
	must(t, err)
	f, err := reopened.ReadTask(ctx, ref)
	must(t, err)
	if f.Title != "root" || f.Stage != "todo" || f.Closed || len(trackerkit.Labels(f)) != 1 || f.Fields["Area"] != "core" {
		t.Fatalf("facts: %+v", f)
	}
	if refs, _ := reopened.ListActive(ctx, nil); len(refs) != 1 || refs[0] != ref {
		t.Fatalf("active = %v", refs)
	}
}
