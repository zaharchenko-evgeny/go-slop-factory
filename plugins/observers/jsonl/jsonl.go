// Package obsjsonl appends redacted telemetry observations to a local JSON Lines file.
package obsjsonl

import (
	"context"
	_ "embed"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// Plugin registers the "jsonl" observer adapter.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "observer-jsonl" }

//go:embed doc.md
var docMD string

func (plugin) Register(r *core.Registry) error {
	r.RegisterObserver("jsonl", New)
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindObserver,
		Name:       "jsonl",
		ConfigPath: "factory.yaml: observers",
		Summary:    "Appends redacted telemetry records to a local JSON Lines file.",
		Doc:        docMD,
	})
	return nil
}

// DefaultPathFor returns the factory's StateDir telemetry path when factoryName is valid,
// otherwise falling back to DefaultPath.
func DefaultPathFor(factoryName string) string {
	if factoryName != "" {
		if sd, err := statekit.NewStateDir(factoryName); err == nil {
			return sd.File(observerkit.DefaultTelemetryFile)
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

func (o *observer) StartTick(ctx context.Context, _ core.TickObservation) (context.Context, func(core.TickObservation)) {
	return ctx, func(obs core.TickObservation) {
		o.write(observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeTick, At: obs.At, Tick: &obs})
	}
}

func (o *observer) ObserveEffect(_ context.Context, obs core.EffectObservation) {
	o.write(observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeEffect, At: obs.At, Effect: &obs})
}

func (o *observer) ObserveStageTransition(_ context.Context, obs core.StageTransitionObservation) {
	o.write(observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeStageTransition, At: obs.At, Stage: &obs})
}

func (o *observer) StartRun(ctx context.Context, obs core.RunStartObservation) (context.Context, map[string]string, func(core.RunEndObservation)) {
	o.write(observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeRunStart, At: obs.At, RunStart: &obs})
	return ctx, nil, func(end core.RunEndObservation) {
		o.write(observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeRunEnd, At: end.At, RunEnd: &end})
	}
}

func (o *observer) ObserveEval(_ context.Context, obs observerkit.EvalObservation) {
	o.write(observerkit.TelemetryRecord{Type: observerkit.TelemetryTypeEval, At: obs.At, Eval: &obs})
}

func (o *observer) Close(context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.err
}

func (o *observer) write(rec observerkit.TelemetryRecord) {
	if rec.At.IsZero() {
		rec.At = time.Now().UTC()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := redact.AppendJSONLine(o.w, o.path, rec); err != nil && o.err == nil {
		o.err = err
	}
}
