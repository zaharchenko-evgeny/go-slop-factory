package observerkit

import (
	"context"
	"slices"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// EvalObservation captures one completed evaluation suite run.
type EvalObservation struct {
	Factory   string        `json:"factory"`
	Evaluator string        `json:"evaluator"`
	Suite     string        `json:"suite"`
	Candidate string        `json:"candidate"`
	Baseline  string        `json:"baseline,omitempty"`
	Tasks     int           `json:"tasks"`
	Passed    int           `json:"passed"`
	PassRate  float64       `json:"pass_rate"`
	DeltaRate float64       `json:"delta_rate,omitempty"`
	CostUSD   float64       `json:"cost_usd,omitempty"`
	Duration  time.Duration `json:"duration_ns"`
	Err       string        `json:"error,omitempty"`
	At        time.Time     `json:"at"`
}

const (
	TelemetryTypeTick            = "tick"
	TelemetryTypeEffect          = "effect"
	TelemetryTypeStageTransition = "stage_transition"
	TelemetryTypeRunStart        = "run_start"
	TelemetryTypeRunEnd          = "run_end"
	TelemetryTypeEval            = "eval"

	// DefaultTelemetryFile is the default JSONL telemetry filename inside a StateDir.
	DefaultTelemetryFile = "telemetry.jsonl"
)

// TelemetryRecord is one serialized observation record: Type names which single payload field is set.
type TelemetryRecord struct {
	Type     string                           `json:"type"`
	At       time.Time                        `json:"at"`
	Tick     *core.TickObservation            `json:"tick,omitempty"`
	Effect   *core.EffectObservation          `json:"effect,omitempty"`
	Stage    *core.StageTransitionObservation `json:"stage_transition,omitempty"`
	RunStart *core.RunStartObservation        `json:"run_start,omitempty"`
	RunEnd   *core.RunEndObservation          `json:"run_end,omitempty"`
	Eval     *EvalObservation                 `json:"eval,omitempty"`
}

// DecisionRecord is one append-only redacted snapshot of a live Engine.Tick.
type DecisionRecord struct {
	Seq         int64            `json:"seq,omitempty"`
	At          time.Time        `json:"at"`
	Factory     string           `json:"factory"`
	Environment string           `json:"environment,omitempty"`
	Task        core.TaskRef     `json:"task,omitempty"`
	Event       core.Event       `json:"event"`
	Facts       core.Facts       `json:"facts"`
	Effects     []core.Effect    `json:"effects,omitempty"`
	Traces      []core.RuleTrace `json:"traces,omitempty"`
	Applied     int              `json:"applied"`
	DurationNS  int64            `json:"duration_ns,omitempty"`
	Err         string           `json:"error,omitempty"`
}

// ReplayDiff captures one recorded decision whose effects changed under a candidate workflow.
type ReplayDiff struct {
	Seq        int64        `json:"seq"`
	At         time.Time    `json:"at"`
	Task       core.TaskRef `json:"task"`
	EventKind  string       `json:"event_kind"`
	OldEffects []string     `json:"old_effects"`
	NewEffects []string     `json:"new_effects"`
}

// DecisionReader reads recorded decision snapshots for offline replay.
type DecisionReader interface {
	List(ctx context.Context, since time.Time, limit int) ([]DecisionRecord, error)
	Close(ctx context.Context) error
}

// DecisionStoreSlot is the Registry slot for opening a DecisionReader by path.
const DecisionStoreSlot = "observer.decisions"

// DecisionStoreOpener opens a DecisionReader stored at path.
type DecisionStoreOpener func(ctx context.Context, def core.Definition, path string) (DecisionReader, error)

// ReplayDecisions re-evaluates recorded (Facts, Event) pairs against wf and returns all diffs.
func ReplayDecisions(wf *core.CompiledWorkflow, records []DecisionRecord) []ReplayDiff {
	var diffs []ReplayDiff
	for _, rec := range records {
		var newEffs []core.Effect
		if rec.Event.Kind == core.EventScheduleTick && rec.Event.Task.ID != "" {
			newEffs, _ = core.ReconcileDecide(wf, rec.Facts, rec.Environment, rec.At)
		} else {
			newEffs, _ = core.Decide(wf, rec.Facts, rec.Event)
		}
		oldKeys := effectKeyList(rec.Effects)
		newKeys := effectKeyList(newEffs)
		if slices.Equal(oldKeys, newKeys) {
			continue
		}
		diffs = append(diffs, ReplayDiff{
			Seq:        rec.Seq,
			At:         rec.At,
			Task:       rec.Task,
			EventKind:  rec.Event.Kind,
			OldEffects: oldKeys,
			NewEffects: newKeys,
		})
	}
	return diffs
}

func effectKeyList(effs []core.Effect) []string {
	out := make([]string, len(effs))
	for i, e := range effs {
		out[i] = e.Key
	}
	return out
}

// EvalObserver is implemented by telemetry adapters that record evaluation results.
type EvalObserver interface {
	ObserveEval(context.Context, EvalObservation)
}
