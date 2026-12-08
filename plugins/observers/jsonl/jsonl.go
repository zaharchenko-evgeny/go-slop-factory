// Package obsjsonl appends redacted telemetry observations to a local JSON Lines file.
package obsjsonl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
)

// Record types, one per Observer callback.
const (
	TypeTick            = "tick"
	TypeEffect          = "effect"
	TypeStageTransition = "stage_transition"
	TypeRunStart        = "run_start"
	TypeRunEnd          = "run_end"
	TypeEval            = "eval"
)

// Record is one line of the telemetry file: Type names which single payload field is set.
type Record struct {
	Type     string                           `json:"type"`
	At       time.Time                        `json:"at"`
	Tick     *core.TickObservation            `json:"tick,omitempty"`
	Effect   *core.EffectObservation          `json:"effect,omitempty"`
	Stage    *core.StageTransitionObservation `json:"stage_transition,omitempty"`
	RunStart *core.RunStartObservation        `json:"run_start,omitempty"`
	RunEnd   *core.RunEndObservation          `json:"run_end,omitempty"`
	Eval     *core.EvalObservation            `json:"eval,omitempty"`
}

// Plugin registers the "jsonl" observer adapter.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "observer-jsonl" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterObserver("jsonl", New)
	return nil
}

// DefaultPathFor returns the factory's StateDir telemetry path when factoryName is valid,
// otherwise falling back to DefaultPath.
func DefaultPathFor(factoryName string) string {
	if factoryName != "" {
		if sd, err := state.NewStateDir(factoryName); err == nil {
			return sd.TelemetryPath()
		}
	}
	return DefaultPath()
}

// DefaultPath is telemetry.jsonl under $FACTORY_STATE, or under the temp dir when unset.
func DefaultPath() string {
	dir := os.Getenv("FACTORY_STATE")
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "telemetry.jsonl")
}

type observer struct {
	name string
	path string
	w    io.Writer // when set, records go here instead of the file
	mu   sync.Mutex
	err  error // first write failure, reported by Close
}

// New builds the observer. cfg["writer"] (an io.Writer) wins, then cfg["path"], then DefaultPathFor(cfg["factory"]).
func New(name string, cfg map[string]any) (core.Observer, error) {
	if w, ok := cfg["writer"].(io.Writer); ok {
		return &observer{name: name, w: w}, nil
	}
	path, _ := cfg["path"].(string)
	if path == "" {
		factoryName, _ := cfg["factory"].(string)
		path = DefaultPathFor(factoryName)
	}
	return &observer{name: name, path: path}, nil
}

func (o *observer) Name() string { return o.name }

func (o *observer) ObserveTick(_ context.Context, obs core.TickObservation) {
	o.write(Record{Type: TypeTick, At: obs.At, Tick: &obs})
}

func (o *observer) ObserveEffect(_ context.Context, obs core.EffectObservation) {
	o.write(Record{Type: TypeEffect, At: obs.At, Effect: &obs})
}

func (o *observer) ObserveStageTransition(_ context.Context, obs core.StageTransitionObservation) {
	o.write(Record{Type: TypeStageTransition, At: obs.At, Stage: &obs})
}

func (o *observer) StartRun(ctx context.Context, obs core.RunStartObservation) (context.Context, map[string]string, func(core.RunEndObservation)) {
	o.write(Record{Type: TypeRunStart, At: obs.At, RunStart: &obs})
	return ctx, nil, func(end core.RunEndObservation) {
		o.write(Record{Type: TypeRunEnd, At: end.At, RunEnd: &end})
	}
}

func (o *observer) ObserveEval(_ context.Context, obs core.EvalObservation) {
	o.write(Record{Type: TypeEval, At: obs.At, Eval: &obs})
}

func (o *observer) Close(context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.err
}

func (o *observer) write(rec Record) {
	if rec.At.IsZero() {
		rec.At = time.Now().UTC()
	}
	line, err := encode(rec)
	o.mu.Lock()
	defer o.mu.Unlock()
	if err == nil {
		err = o.append(line)
	}
	if err != nil && o.err == nil {
		o.err = err
	}
}

func (o *observer) append(line []byte) error {
	if o.w != nil {
		if _, err := o.w.Write(line); err != nil {
			return fmt.Errorf("write telemetry record: %w", err)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(o.path), 0o755); err != nil {
		return fmt.Errorf("create telemetry dir: %w", err)
	}
	f, err := os.OpenFile(o.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open telemetry file: %w", err)
	}
	_, err = f.Write(line)
	return errors.Join(err, f.Close())
}

// encode redacts every string value, not the encoded line, so escapes in JSON stay intact.
func encode(rec Record) ([]byte, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return nil, fmt.Errorf("encode telemetry record: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep nanosecond durations exact
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return nil, fmt.Errorf("decode telemetry record: %w", err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(redactTree(tree)); err != nil {
		return nil, fmt.Errorf("encode telemetry record: %w", err)
	}
	return buf.Bytes(), nil
}

func redactTree(v any) any {
	switch t := v.(type) {
	case string:
		return redact.String(t)
	case map[string]any:
		for k, x := range t {
			t[k] = redactTree(x)
		}
	case []any:
		for i, x := range t {
			t[i] = redactTree(x)
		}
	}
	return v
}
