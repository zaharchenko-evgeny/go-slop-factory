package common

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// EvictIdle reads the active set again right before each delete, so a target a run claimed while
// another target's workspace was being inspected survives the pass.
func TestEvictIdleSkipsATargetClaimedDuringInspection(t *testing.T) {
	ctx := context.Background()
	var deleted []string
	c := &Containers{}
	*c = Containers{
		Noun: "pod", Book: &Book{},
		Now:      func() time.Time { return time.Unix(1, 0) },
		OwnName:  func(id core.RunID) string { return string(id) },
		TaskName: func(taskKey string) string { return taskKey },
		ListIdle: func(context.Context, func(string) bool) ([]IdleTarget, error) {
			return []IdleTarget{{Name: "r1", Since: time.Unix(0, 0)}, {Name: "r2", Since: time.Unix(0, 1)}}, nil
		},
		CleanIdle: func(_ context.Context, name string) (bool, error) {
			if name == "r2" {
				// a new run of r2 starts while its workspace is inspected
				if err := c.Begin("r2"); err != nil {
					return false, err
				}
			}
			return true, nil
		},
		DeleteIfIdle: func(_ context.Context, name string) (bool, error) {
			deleted = append(deleted, name)
			return true, nil
		},
		DeleteTarget: func(context.Context, string) error { return nil },
	}
	evicted, err := c.EvictIdle(ctx)
	if err != nil {
		t.Fatalf("EvictIdle: %v", err)
	}
	if !slices.Equal(deleted, []string{"r1"}) || !slices.Equal(evicted, []string{"r1"}) {
		t.Fatalf("deleted = %v, evicted = %v; want r1 only, r2 was claimed during the inspection", deleted, evicted)
	}
}
