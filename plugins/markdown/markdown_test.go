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

func TestPluginRegisters(t *testing.T) {
	r := core.NewRegistry()
	must(t, r.Register(Plugin()))
	tr, err := r.NewTracker("md", core.ProviderConfig{Adapter: "markdown", Config: map[string]any{"path": t.TempDir()}})
	if err != nil || tr.Name() != "md" {
		t.Fatalf("tracker %v err %v", tr, err)
	}
	if _, err := r.NewTracker("md", core.ProviderConfig{Adapter: "markdown"}); err == nil {
		t.Fatal("path is required")
	}
}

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

func TestCreateTaskWritesMarkdownFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tasks")
	tr, err := New("md", trackerkit.Config{Adapter: adapter, Path: dir})
	must(t, err)
	c := tr.(core.TaskCreator)
	ctx := context.Background()
	if _, err := c.CreateTask(ctx, core.NewTaskSpec{Title: ""}); err == nil {
		t.Fatal("expected error for empty title")
	}
	ref, err := c.CreateTask(ctx, core.NewTaskSpec{Title: "root", Body: "hello", Stage: "todo", Labels: []string{"bug"}, Fields: map[string]string{"Area": "core"}})
	must(t, err)
	raw, err := os.ReadFile(filepath.Join(dir, ref.ID+".md"))
	must(t, err)
	if s := string(raw); !strings.Contains(s, "title: root") || !strings.Contains(s, "stage: todo") || !strings.Contains(s, "hello") {
		t.Fatalf("file:\n%s", s)
	}
	f, err := tr.ReadTask(ctx, ref)
	must(t, err)
	if f.Title != "root" || f.Stage != "todo" || f.Fields["Area"] != "core" || len(trackerkit.Labels(f)) != 1 {
		t.Fatalf("facts: %+v", f)
	}
}

// Agents apply outcomes in processes of their own, so two trackers over one store must not lose a label.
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
			}
		})
	}
	wg.Wait()
	task, err := first.ReadTask(t.Context(), ref)
	if err != nil || len(trackerkit.Labels(task)) != writers*labels {
		t.Fatalf("%d labels, %v, want %d", len(trackerkit.Labels(task)), err, writers*labels)
	}
}
