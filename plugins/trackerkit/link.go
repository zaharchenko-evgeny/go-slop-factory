package trackerkit

import (
	"context"
	"errors"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// SubtaskLinker is implemented by a tracker that shows a task as a subtask of another one. The text of a
// subtask names its parent anyway, so a tracker that cannot link the two does nothing.
type SubtaskLinker interface {
	// LinkSubtask makes child, a task of this tracker, a subtask of the task parent of the tracker on.
	LinkSubtask(ctx context.Context, child string, on core.Tracker, parent string) error
}

// Refused reports whether a service answered that it does not do this, which a repeat does not change.
func Refused(err error) bool {
	var he *HTTPError
	return errors.As(err, &he) && slices.Contains([]int{400, 403, 404, 410, 422}, he.Status)
}
