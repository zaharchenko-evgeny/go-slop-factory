package trackerkit

import (
	"context"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// FindTask returns the task that CreateTask made with key.
func (b *Base) FindTask(ctx context.Context, key string) (core.TaskRef, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.findKey(ctx, key)
}

func (b *Base) findKey(ctx context.Context, key string) (core.TaskRef, bool, error) {
	if key == "" {
		return core.TaskRef{}, false, nil
	}
	all, err := b.store.All(ctx)
	if err != nil {
		return core.TaskRef{}, false, err
	}
	for _, t := range all {
		if t.Key == key {
			return core.TaskRef{Tracker: b.name, ID: t.ID}, true, nil
		}
	}
	return core.TaskRef{}, false, nil
}
