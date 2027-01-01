package cli

import (
	"context"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func parseTaskRef(raw, trackerOverride string) core.TaskRef {
	if trackerOverride != "" {
		return core.TaskRef{Tracker: trackerOverride, ID: raw}
	}
	if t, id, ok := strings.Cut(raw, ":"); ok {
		return core.TaskRef{Tracker: t, ID: id}
	}
	return core.TaskRef{ID: raw}
}

// bindTask resolves the environment and tracker of a task through the engine's single binding. A ref
// without an ID stays empty: the event has no task.
func bindTask(ctx context.Context, eng *core.Engine, envName string, ref core.TaskRef) (string, core.TaskRef, error) {
	env, _, tracker, err := eng.ResolveEnvironment(ctx, envName, ref.Tracker, ref.ID)
	if err != nil {
		return "", ref, err
	}
	if ref.ID == "" {
		return env, core.TaskRef{}, nil
	}
	ref.Tracker = tracker
	return env, ref, nil
}
