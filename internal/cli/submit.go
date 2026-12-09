package cli

import (
	"fmt"
	"strconv"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// queuedNote explains a queued submission.
const queuedNote = "another driver holds the lock; the daemon applies it on its next pass"

// uniqueKey is the delivery key of one CLI submission: each invocation is its own event.
func uniqueKey(parts ...string) string {
	return core.EffectKey(append(parts, strconv.FormatInt(time.Now().UnixNano(), 36))...)
}

// printSubmit prints the tick of a submitted event, or that it was queued.
func (a *App) printSubmit(key string, res core.SubmitResult, jsonOut bool) error {
	if jsonOut {
		if res.Queued {
			return writeJSON(a.Stdout, res)
		}
		return writeJSON(a.Stdout, res.Tick)
	}
	if res.Queued {
		fmt.Fprintf(a.Stdout, "queued %s: %s\n", key, queuedNote)
	} else if res.Tick != nil {
		printTickResult(a.Stdout, res.Tick)
	}
	return nil
}
