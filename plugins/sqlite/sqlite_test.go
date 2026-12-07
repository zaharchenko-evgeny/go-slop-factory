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
	cfg := core.TrackerConfig{Adapter: "sqlite", Path: filepath.Join(t.TempDir(), "t.db")}
	ctx := context.Background()

	s, err := openStore(cfg.Path)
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
	if _, err := r.NewTracker("x", core.TrackerConfig{Adapter: "sqlite"}); err == nil {
		t.Fatal("path is required")
	}
}
