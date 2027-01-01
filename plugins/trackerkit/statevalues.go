package trackerkit

import (
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// StateSlot prefixes the slot of a comment that keeps one process value.
const StateSlot = "state."

// StateValues reads the process values kept on a task. It trusts only comments the factory, or
// someone who may change the task, wrote: on a shared tracker anyone can post one that looks like state.
func StateValues(tf core.TaskFacts) (map[string]any, error) {
	out := map[string]any{}
	for _, c := range Comments(tf) {
		key, ok := strings.CutPrefix(c.Slot, StateSlot)
		if !ok || !c.Trusted {
			continue
		}
		value, ok, err := ParseValue(key, c.Body)
		if err != nil {
			return nil, fmt.Errorf("the state comment of %s cannot be read: %w", key, err)
		}
		if ok {
			out[key] = value
		}
	}
	return out, nil
}

// StateComment is the effect that writes one process value to the task target.
func StateComment(target core.Ref, key string, value any) (core.Effect, error) {
	body, err := FormatValue(key, value)
	if err != nil {
		return core.Effect{}, fmt.Errorf("state %s: %w", key, err)
	}
	return core.Effect{Kind: EffectCommentUpsert, Target: target, Args: map[string]any{"slot": StateSlot + key, "body": body}}, nil
}

// NoMarkers defuses factory markers in text from outside.
func NoMarkers(text string) string {
	return strings.ReplaceAll(text, "<!-- factory:", "&lt;!-- factory:")
}
