package sqlite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"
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
		s, err := openStore(context.Background(), cfg.Path)
		must(t, err)
		t.Cleanup(func() { s.db.Close() })
		return kittest.Harness{
			Tracker: trackerkit.NewBase("t", cfg, s),
			Put:     func(tk *trackerkit.Task) { must(t, s.Save(context.Background(), tk)) },
			Edit: func(id string, fn func(*trackerkit.Task)) {
				tk, err := s.Load(context.Background(), id)
				must(t, err)
				fn(tk)
				must(t, s.Save(context.Background(), tk))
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

	s, err := openStore(ctx, dbPath)
	must(t, err)
	must(t, s.Save(ctx, &trackerkit.Task{ID: "S-1", Title: "persist me", Stage: "todo"}))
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
	dbPath := filepath.Join(t.TempDir(), "sub", "tasks.sqlite")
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

func TestCloseClosesDatabase(t *testing.T) {
	s, err := openStore(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	must(t, err)
	var tr core.Tracker = trackerkit.NewBase("t", trackerkit.Config{}, s)
	c, ok := tr.(io.Closer)
	if !ok {
		t.Fatal("sqlite tracker does not implement io.Closer")
	}
	must(t, c.Close())
	if err := s.db.Ping(); err == nil {
		t.Fatal("database still open after Close")
	}
}

func TestCancelledContextIsRespected(t *testing.T) {
	tr, err := New("t", trackerkit.Config{Path: filepath.Join(t.TempDir(), "t.db")})
	must(t, err)
	t.Cleanup(func() { tr.(io.Closer).Close() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tr.(core.TaskCreator).CreateTask(ctx, core.NewTaskSpec{Title: "x"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("CreateTask err = %v, want context.Canceled", err)
	}
	if _, err := tr.ListActive(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("ListActive err = %v, want context.Canceled", err)
	}
	if _, err := tr.ReadTask(ctx, core.TaskRef{ID: "T-1"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReadTask err = %v, want context.Canceled", err)
	}
}

func TestConcurrentNewOnSameDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr, err := New("t", trackerkit.Config{Path: path})
			if err == nil {
				_, err = tr.ListActive(context.Background(), nil)
				err = errors.Join(err, tr.(io.Closer).Close())
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("New %d: %v", i, err)
		}
	}
	s, err := openStore(context.Background(), path)
	must(t, err)
	defer s.db.Close()
	var mode string
	must(t, s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode))
	if mode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}
}

// Agents apply outcomes in processes of their own, so two trackers over one store must not lose a label.
func TestTwoTrackersDoNotLoseUpdates(t *testing.T) {
	cfg := trackerkit.Config{Path: filepath.Join(t.TempDir(), "t.db")}
	open := func() core.Tracker {
		tr, err := New("t", cfg)
		if err != nil {
			t.Fatal(err)
		}
		if c, ok := tr.(io.Closer); ok {
			t.Cleanup(func() { c.Close() })
		}
		return tr
	}
	first := open()
	ref, err := first.(core.TaskCreator).CreateTask(t.Context(), core.NewTaskSpec{Title: "T"})
	if err != nil {
		t.Fatal(err)
	}
	const writers, labels = 4, 15
	var wg sync.WaitGroup
	for w := range writers {
		tr := open()
		wg.Go(func() {
			for i := range labels {
				if err := tr.Apply(t.Context(), core.Effect{Kind: trackerkit.EffectLabelSet, Target: core.Ref{Kind: "task", ID: ref.ID}, Args: map[string]any{"value": fmt.Sprintf("l-%d-%d", w, i)}}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	task, err := first.ReadTask(t.Context(), ref)
	if err != nil || len(trackerkit.Labels(task)) != writers*labels {
		t.Fatalf("%d labels, %v, want %d", len(trackerkit.Labels(task)), err, writers*labels)
	}
}
