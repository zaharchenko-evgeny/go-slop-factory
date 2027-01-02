package runtimekit

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// startedByKey is the run.finished data key that carries StartedBy to the next run of a chain.
const startedByKey = "started_by"

// maxStartEvent bounds the event JSON in the environment and the prompt: Linux refuses a longer
// variable at 128 KiB, and a harness may pass the whole prompt as one argument.
const maxStartEvent = 64 << 10

// StartedBy describes the event behind a run without a task. Such a run has no tracker to read its
// work from, so the event is its only input. A run.finished event hands on the one it carries, so
// every node of an after: chain sees the webhook or schedule tick that began it.
func StartedBy(ev core.Event) map[string]any {
	if by, ok := ev.Data[startedByKey].(map[string]any); ok && ev.Kind == core.EventRunFinished {
		return by
	}
	return map[string]any{"kind": ev.Kind, "at": ev.At.UTC().Format(time.RFC3339), "data": ev.Data}
}

// DataSeen is the event data key of what an agent reports with the last comment it has read (RunMeta.Seen):
// a comment after it still waits for an agent.
const DataSeen = "seen"

// FinishedData adds the event behind meta's run and the last comment it read to the data of its
// run.finished event.
func FinishedData(meta RunMeta, data map[string]any) map[string]any {
	if meta.StartedBy != nil {
		data[startedByKey] = meta.StartedBy
	}
	if meta.Seen != "" {
		data[DataSeen] = meta.Seen
	}
	return data
}

// RenderStartEvent renders by as one line of JSON, or "" for nil. Data over the size bound is dropped
// and "truncated": true takes its place, so a reader never parses half an event.
func RenderStartEvent(by map[string]any) (string, error) {
	if by == nil {
		return "", nil
	}
	b, err := json.Marshal(by)
	if err == nil && len(b) > maxStartEvent {
		b, err = json.Marshal(map[string]any{"kind": by["kind"], "at": by["at"], "truncated": true, "size": len(b)})
	}
	if err != nil {
		return "", fmt.Errorf("render start event: %w", err)
	}
	return string(b), nil
}
