package markdown

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit/kittest"
)

func harness(t *testing.T) kittest.Harness {
	cfg := kittest.Config()
	cfg.Adapter = adapter
	cfg.Path = filepath.Join(t.TempDir(), "tasks")
	tr, err := New("t", cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := &store{dir: cfg.Path}
	return kittest.Harness{
		Tracker: tr,
		Put:     func(tk *trackerkit.Task) { must(t, s.Save(context.Background(), tk)) },
		Edit: func(id string, fn func(*trackerkit.Task)) {
			tk, err := s.Load(context.Background(), id)
			must(t, err)
			fn(tk)
			must(t, s.Save(context.Background(), tk))
		},
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestConformance(t *testing.T) { kittest.Run(t, harness) }

func TestFileRoundTripAndHandEditedFrontmatter(t *testing.T) {
	h := harness(t)
	h.Put(&trackerkit.Task{ID: "A-1", Title: "Hello: world", Body: "line1\n\n---\nline after rule", Stage: "todo"})
	f, err := h.Tracker.ReadTask(context.Background(), core.TaskRef{ID: "A-1"})
	must(t, err)
	cfgPath := f.URL
	raw, _ := os.ReadFile(cfgPath)
	if !strings.HasPrefix(string(raw), "---\n") {
		t.Fatalf("not a frontmatter file:\n%s", raw)
	}
	if f.Title != "Hello: world" || trackerkit.Body(f) != "line1\n\n---\nline after rule" {
		t.Fatalf("round trip lost data: %+v", f)
	}
	// A human edits the file: add a comment by hand.
	edited := strings.Replace(string(raw), "stage: todo", "stage: review\ncomments:\n  - id: h1\n    author: alice\n    body: please look\n", 1)
	must(t, os.WriteFile(cfgPath, []byte(edited), 0o644))
	f, err = h.Tracker.ReadTask(context.Background(), core.TaskRef{ID: "A-1"})
	must(t, err)
	if f.Stage != "review" || len(trackerkit.Comments(f)) != 1 || trackerkit.Comments(f)[0].IsBot {
		t.Fatalf("hand edit not read: %+v", f)
	}
	// No temp files are left behind by atomic writes.
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(cfgPath), "*.tmp"))
	if len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestInvalidIDsRejected(t *testing.T) {
	h := harness(t)
	for _, id := range []string{"../x", "a/b", ".hidden", ""} {
		if _, err := h.Tracker.ReadTask(context.Background(), core.TaskRef{ID: id}); err == nil {
			t.Fatalf("id %q accepted", id)
		}
	}
}

// Agents apply outcomes and people answer in processes of their own, so two trackers over one store must
// not lose a label or an answer.
func TestTwoTrackersDoNotLoseUpdates(t *testing.T) {
	cfg := trackerkit.Config{Path: t.TempDir()}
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
