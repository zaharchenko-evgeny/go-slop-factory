package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// RunUsage records optional token and dollar usage collected from an agent run.
// shortcut: built-in claude/codex/pi adapters still invoke text mode; UsageParser extracts JSON when emitted, switch CLI flags once stdout outcome framing is isolated.
type RunUsage struct {
	InputTokens  int64   `json:"input_tokens,omitempty"`
	OutputTokens int64   `json:"output_tokens,omitempty"`
	CacheTokens  int64   `json:"cache_tokens,omitempty"`
	CostUSD      float64 `json:"cost_usd,omitempty"`
}

// IsZero reports whether all token and dollar usage fields are zero.
func (u RunUsage) IsZero() bool {
	return u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheTokens == 0 && u.CostUSD == 0
}

// TickObservation captures one Engine.Tick cycle.
type TickObservation struct {
	Factory      string        `json:"factory"`
	Environment  string        `json:"environment,omitempty"`
	Task         TaskRef       `json:"task,omitempty"`
	EventKind    string        `json:"event_kind"`
	EventKey     string        `json:"event_key,omitempty"`
	Stage        string        `json:"stage,omitempty"`
	MatchedRules int           `json:"matched_rules"`
	Effects      int           `json:"effects"`
	Applied      int           `json:"applied"`
	DryRun       bool          `json:"dry_run,omitempty"`
	Duration     time.Duration `json:"duration_ns"`
	Err          string        `json:"error,omitempty"`
	At           time.Time     `json:"at"`
	// Result carries the full TickResult for observers that persist decision snapshots (omitted from default JSON).
	Result *TickResult `json:"-"`
}

// EffectObservation captures one applied or rejected effect.
type EffectObservation struct {
	Factory     string        `json:"factory"`
	Environment string        `json:"environment,omitempty"`
	Task        TaskRef       `json:"task,omitempty"`
	Key         string        `json:"key"`
	Kind        string        `json:"kind"`
	TargetKind  string        `json:"target_kind,omitempty"`
	Status      string        `json:"status"` // "applied", "precondition_failed", "error"
	Duration    time.Duration `json:"duration_ns"`
	Err         string        `json:"error,omitempty"`
	At          time.Time     `json:"at"`
}

// StageTransitionObservation captures a stage.set mutation with prior stage dwell time.
type StageTransitionObservation struct {
	Factory     string        `json:"factory"`
	Environment string        `json:"environment,omitempty"`
	Task        TaskRef       `json:"task,omitempty"`
	FromStage   string        `json:"from_stage"`
	ToStage     string        `json:"to_stage"`
	StageAge    time.Duration `json:"stage_age_ns,omitempty"`
	At          time.Time     `json:"at"`
}

// RunStartObservation captures the start of one agent execution.
type RunStartObservation struct {
	RunID       RunID     `json:"run_id"`
	Factory     string    `json:"factory"`
	Environment string    `json:"environment,omitempty"`
	Task        TaskRef   `json:"task,omitempty"`
	Stage       string    `json:"stage,omitempty"`
	Node        string    `json:"node"`
	Agent       string    `json:"agent,omitempty"`
	Model       string    `json:"model,omitempty"`
	Harness     string    `json:"harness,omitempty"`
	Executor    string    `json:"executor,omitempty"`
	At          time.Time `json:"at"`
}

// RunEndObservation captures the terminal result of one agent execution.
type RunEndObservation struct {
	RunID       RunID         `json:"run_id"`
	Factory     string        `json:"factory"`
	Environment string        `json:"environment,omitempty"`
	Task        TaskRef       `json:"task,omitempty"`
	Stage       string        `json:"stage,omitempty"`
	Node        string        `json:"node"`
	Agent       string        `json:"agent,omitempty"`
	Model       string        `json:"model,omitempty"`
	Harness     string        `json:"harness,omitempty"`
	Executor    string        `json:"executor,omitempty"`
	State       RunState      `json:"state"`
	Outcome     string        `json:"outcome,omitempty"`
	ExitCode    int           `json:"exit_code,omitempty"`
	Note        string        `json:"note,omitempty"`
	Duration    time.Duration `json:"duration_ns"`
	Usage       RunUsage      `json:"usage,omitempty"`
	Err         string        `json:"error,omitempty"`
	At          time.Time     `json:"at"`
}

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

// Observer receives read-only telemetry from Engine, Surfaces, CLI, and Evaluators.
// Implementations must be safe for concurrent use and must never mutate workflow state.
type Observer interface {
	Name() string
	// StartTick opens a span for one Engine.Tick so effects applied during the tick inherit its trace context.
	StartTick(ctx context.Context, obs TickObservation) (context.Context, func(TickObservation))
	ObserveEffect(ctx context.Context, obs EffectObservation)
	ObserveStageTransition(ctx context.Context, obs StageTransitionObservation)
	// StartRun opens a span for one agent run and may return extra environment variables
	// (such as TRACEPARENT) to inject into the child agent process.
	StartRun(ctx context.Context, obs RunStartObservation) (context.Context, map[string]string, func(RunEndObservation))
	ObserveEval(ctx context.Context, obs EvalObservation)
	Close(ctx context.Context) error
}

// OpenObserver constructs and composes every enabled observer declared in def.Factory.Observers.
// Callers must invoke Close(ctx) when done to flush buffered telemetry.
func OpenObserver(def Definition, reg *Registry) (Observer, error) {
	if reg == nil {
		return NopObserver{}, nil
	}
	var observers []Observer
	for _, spec := range def.Factory.Observers {
		if !spec.IsEnabled() {
			continue
		}
		cfg := make(map[string]any, len(spec.Config)+1)
		maps.Copy(cfg, spec.Config)
		if _, has := cfg["factory"]; !has && def.Factory.Name != "" {
			cfg["factory"] = def.Factory.Name
		}
		obs, err := reg.NewObserver(spec.Name, spec.EffectiveAdapter(), cfg)
		if err != nil {
			_ = NewMultiObserver(observers...).Close(context.Background())
			return nil, fmt.Errorf("init observer %q (%s): %w", spec.Name, spec.EffectiveAdapter(), err)
		}
		observers = append(observers, obs)
	}
	return NewMultiObserver(observers...), nil
}

// NopObserver discards all observations.
type NopObserver struct{}

func (NopObserver) Name() string { return "nop" }
func (NopObserver) StartTick(ctx context.Context, _ TickObservation) (context.Context, func(TickObservation)) {
	return ctx, func(TickObservation) {}
}
func (NopObserver) ObserveEffect(context.Context, EffectObservation)                   {}
func (NopObserver) ObserveStageTransition(context.Context, StageTransitionObservation) {}
func (NopObserver) StartRun(ctx context.Context, _ RunStartObservation) (context.Context, map[string]string, func(RunEndObservation)) {
	return ctx, nil, func(RunEndObservation) {}
}
func (NopObserver) ObserveEval(context.Context, EvalObservation) {}
func (NopObserver) Close(context.Context) error                  { return nil }

// MultiObserver fans observations out to every child Observer in order.
type MultiObserver struct {
	observers []Observer
}

// NewMultiObserver composes observers, returning NopObserver when empty or the single observer directly.
func NewMultiObserver(observers ...Observer) Observer {
	filtered := make([]Observer, 0, len(observers))
	for _, o := range observers {
		if o != nil {
			filtered = append(filtered, o)
		}
	}
	switch len(filtered) {
	case 0:
		return NopObserver{}
	case 1:
		return filtered[0]
	default:
		return &MultiObserver{observers: filtered}
	}
}

func (m *MultiObserver) Name() string { return "multi" }

func (m *MultiObserver) StartTick(ctx context.Context, obs TickObservation) (context.Context, func(TickObservation)) {
	ends := make([]func(TickObservation), 0, len(m.observers))
	cur := ctx
	for _, o := range m.observers {
		nextCtx, end := o.StartTick(cur, obs)
		if nextCtx != nil {
			cur = nextCtx
		}
		if end != nil {
			ends = append(ends, end)
		}
	}
	return cur, func(endObs TickObservation) {
		for i := len(ends) - 1; i >= 0; i-- {
			ends[i](endObs)
		}
	}
}

func (m *MultiObserver) ObserveEffect(ctx context.Context, obs EffectObservation) {
	for _, o := range m.observers {
		o.ObserveEffect(ctx, obs)
	}
}

func (m *MultiObserver) ObserveStageTransition(ctx context.Context, obs StageTransitionObservation) {
	for _, o := range m.observers {
		o.ObserveStageTransition(ctx, obs)
	}
}

func (m *MultiObserver) StartRun(ctx context.Context, obs RunStartObservation) (context.Context, map[string]string, func(RunEndObservation)) {
	var env map[string]string
	ends := make([]func(RunEndObservation), 0, len(m.observers))
	cur := ctx
	for _, o := range m.observers {
		nextCtx, childEnv, end := o.StartRun(cur, obs)
		if nextCtx != nil {
			cur = nextCtx
		}
		if len(childEnv) > 0 {
			if env == nil {
				env = map[string]string{}
			}
			maps.Copy(env, childEnv)
		}
		if end != nil {
			ends = append(ends, end)
		}
	}
	return cur, env, func(endObs RunEndObservation) {
		for i := len(ends) - 1; i >= 0; i-- {
			ends[i](endObs)
		}
	}
}

func (m *MultiObserver) ObserveEval(ctx context.Context, obs EvalObservation) {
	for _, o := range m.observers {
		o.ObserveEval(ctx, obs)
	}
}

func (m *MultiObserver) Close(ctx context.Context) error {
	var errs []error
	for _, o := range m.observers {
		if err := o.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// TelemetryType values tag one TelemetryRecord line, one per Observer callback.
const (
	TelemetryTypeTick            = "tick"
	TelemetryTypeEffect          = "effect"
	TelemetryTypeStageTransition = "stage_transition"
	TelemetryTypeRunStart        = "run_start"
	TelemetryTypeRunEnd          = "run_end"
	TelemetryTypeEval            = "eval"
)

// TelemetryRecord is one serialized observation record: Type names which single payload field is set.
type TelemetryRecord struct {
	Type     string                      `json:"type"`
	At       time.Time                   `json:"at"`
	Tick     *TickObservation            `json:"tick,omitempty"`
	Effect   *EffectObservation          `json:"effect,omitempty"`
	Stage    *StageTransitionObservation `json:"stage_transition,omitempty"`
	RunStart *RunStartObservation        `json:"run_start,omitempty"`
	RunEnd   *RunEndObservation          `json:"run_end,omitempty"`
	Eval     *EvalObservation            `json:"eval,omitempty"`
}

// DecisionRecord is one append-only redacted snapshot of a live Engine.Tick.
type DecisionRecord struct {
	Seq         int64       `json:"seq,omitempty"`
	At          time.Time   `json:"at"`
	Factory     string      `json:"factory"`
	Environment string      `json:"environment,omitempty"`
	Task        TaskRef     `json:"task,omitempty"`
	Event       Event       `json:"event"`
	Facts       Facts       `json:"facts"`
	Effects     []Effect    `json:"effects,omitempty"`
	Traces      []RuleTrace `json:"traces,omitempty"`
	Applied     int         `json:"applied"`
	DurationNS  int64       `json:"duration_ns,omitempty"`
	Err         string      `json:"error,omitempty"`
}

// ReplayDiff captures one recorded decision whose effects changed under a candidate workflow.
type ReplayDiff struct {
	Seq        int64     `json:"seq"`
	At         time.Time `json:"at"`
	Task       TaskRef   `json:"task"`
	EventKind  string    `json:"event_kind"`
	OldEffects []string  `json:"old_effects"`
	NewEffects []string  `json:"new_effects"`
}

// DecisionReader reads recorded decision snapshots for offline replay.
type DecisionReader interface {
	List(ctx context.Context, since time.Time, limit int) ([]DecisionRecord, error)
	Close(ctx context.Context) error
}

// DecisionStoreSlot is the Registry slot for opening a DecisionReader by path.
const DecisionStoreSlot = "observer.decisions"

// DecisionStoreOpener opens a DecisionReader stored at path.
type DecisionStoreOpener func(path string) (DecisionReader, error)

// ReplayDecisions re-evaluates recorded (Facts, Event) pairs against wf and returns all diffs.
func ReplayDecisions(wf *CompiledWorkflow, records []DecisionRecord) []ReplayDiff {
	var diffs []ReplayDiff
	for _, rec := range records {
		var newEffs []Effect
		if rec.Event.Kind == EventScheduleTick && rec.Event.Task.ID != "" {
			newEffs, _ = ReconcileDecide(wf, rec.Facts, rec.Environment, rec.At)
		} else {
			newEffs, _ = Decide(wf, rec.Facts, rec.Event)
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

func effectKeyList(effs []Effect) []string {
	out := make([]string, len(effs))
	for i, e := range effs {
		out[i] = e.Key
	}
	return out
}
