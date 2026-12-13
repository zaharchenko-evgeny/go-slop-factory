package kittest

import (
	"context"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// commentBodyCases checks that a comment effect with no body fails loudly and posts nothing,
// so a verdict cannot land as a marker-only comment.
func commentBodyCases(t *testing.T, newOne func(*testing.T) Harness, opts Options) {
	t.Run("empty comment body is refused", func(t *testing.T) {
		h := newOne(t)
		ctx := context.Background()
		for _, kind := range []string{trackerkit.EffectCommentPut, trackerkit.EffectCommentUpsert} {
			for _, body := range []any{nil, "", "  \n\t "} {
				e := core.Effect{
					Kind:   kind,
					Target: core.Ref{Kind: "task", Tracker: opts.TrackerName, ID: opts.TaskID},
					Args:   map[string]any{"body": body, "slot": "verdict"},
				}
				if err := h.Tracker.Apply(ctx, e); err == nil || !strings.Contains(err.Error(), kind) {
					t.Fatalf("%s body %v: want an error naming the effect, got %v", kind, body, err)
				}
			}
		}
		f, err := h.Tracker.ReadTask(ctx, core.TaskRef{Tracker: opts.TrackerName, ID: opts.TaskID})
		if err != nil {
			t.Fatal(err)
		}
		if cs := trackerkit.Comments(f); len(cs) != 0 {
			t.Fatalf("an empty body must post nothing: %+v", cs)
		}
	})
}
