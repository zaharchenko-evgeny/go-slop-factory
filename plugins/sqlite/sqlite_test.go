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

// Agents apply outcomes and people answer in processes of their own, so two trackers over one store must
// not lose a label or an answer.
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
				if _, err := tr.(trackerkit.HumanCommenter).AddHumanComment(t.Context(), ref, "alice", "go"); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	task, err := first.ReadTask(t.Context(), ref)
	if got := len(trackerkit.Labels(task)); err != nil || got != writers*labels || len(trackerkit.Comments(task)) != got {
		t.Fatalf("%d labels and %d comments, %v, want %d of each", got, len(trackerkit.Comments(task)), err, writers*labels)
	}
}
