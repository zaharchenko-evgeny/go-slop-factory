package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrRunAlreadyActive is returned by BeginRun when the journal already holds an active run for the task.
var ErrRunAlreadyActive = errors.New("task already has an active run")

// RunMeta describes the identity and placement of one agent run.
// It is constructed once and shared between Journal records and Observer spans.
type RunMeta struct {
	RunID       RunID
	Factory     string
	Environment string
	Task        TaskRef
	Stage       string
	Node        string
	Agent       string
	Model       string
	Harness     string
	Executor    string
	StartKey    string
	StartedAt   time.Time
}

// RunResult captures the terminal state of a finished run.
type RunResult struct {
	State    RunState
	Outcome  string
	ExitCode int
	Note     string
	Usage    RunUsage
	Err      error
	At       time.Time
}

// Record converts meta to the initial pending RunRecord persisted in a Journal.
func (m RunMeta) Record() RunRecord {
	return RunRecord{
		RunID:       m.RunID,
		Factory:     m.Factory,
		Environment: m.Environment,
		Tracker:     m.Task.Tracker,
		TaskID:      m.Task.ID,
		Stage:       m.Stage,
		Node:        m.Node,
		Agent:       m.Agent,
		Model:       m.Model,
		Harness:     m.Harness,
		Executor:    m.Executor,
		StartKey:    m.StartKey,
		State:       RunStatePending,
		StartedAt:   m.StartedAt,
	}
}

// StartObservation converts meta into the RunStartObservation delivered to an Observer.
func (m RunMeta) StartObservation() RunStartObservation {
	return RunStartObservation{
		RunID:       m.RunID,
		Factory:     m.Factory,
		Environment: m.Environment,
		Task:        m.Task,
		Stage:       m.Stage,
		Node:        m.Node,
		Agent:       m.Agent,
		Model:       m.Model,
		Harness:     m.Harness,
		Executor:    m.Executor,
		At:          m.StartedAt,
	}
}

// EndObservation combines meta with res into a self-contained RunEndObservation.
func (m RunMeta) EndObservation(res RunResult) RunEndObservation {
	ended := res.At
	if ended.IsZero() {
		ended = time.Now()
	}
	var dur time.Duration
	if !m.StartedAt.IsZero() && ended.After(m.StartedAt) {
		dur = ended.Sub(m.StartedAt)
	}
	errStr := ""
	if res.Err != nil {
		errStr = res.Err.Error()
	}
	return RunEndObservation{
		RunID:       m.RunID,
		Factory:     m.Factory,
		Environment: m.Environment,
		Task:        m.Task,
		Stage:       m.Stage,
		Node:        m.Node,
		Agent:       m.Agent,
		Model:       m.Model,
		Harness:     m.Harness,
		Executor:    m.Executor,
		State:       res.State,
		Outcome:     res.Outcome,
		ExitCode:    res.ExitCode,
		Note:        res.Note,
		Duration:    dur,
		Usage:       res.Usage,
		Err:         errStr,
		At:          ended,
	}
}

// RunSession coordinates one run's Journal claim/finish and Observer start/end lifecycle.
type RunSession struct {
	Meta    RunMeta
	Ctx     context.Context
	Env     map[string]string
	journal Journal
	endRun  func(RunEndObservation)
	once    sync.Once
}

// BeginRun claims the run in journal (when non-nil) and opens a run span on observer (when non-nil).
func BeginRun(ctx context.Context, journal Journal, observer Observer, meta RunMeta) (*RunSession, error) {
	if meta.StartedAt.IsZero() {
		meta.StartedAt = time.Now()
	}
	if journal != nil {
		claimed, err := journal.ClaimRun(ctx, meta.Record())
		if err != nil {
			return nil, fmt.Errorf("claim run %s: %w", meta.RunID, err)
		}
		if !claimed {
			return nil, ErrRunAlreadyActive
		}
	}
	return ObserveRun(ctx, journal, observer, meta), nil
}

// ObserveRun opens an observation for a run that already holds its journal claim.
func ObserveRun(ctx context.Context, journal Journal, observer Observer, meta RunMeta) *RunSession {
	if observer == nil {
		observer = NopObserver{}
	}
	runCtx, env, endRun := observer.StartRun(ctx, meta.StartObservation())
	if runCtx == nil {
		runCtx = ctx
	}
	return &RunSession{
		Meta:    meta,
		Ctx:     runCtx,
		Env:     env,
		journal: journal,
		endRun:  endRun,
	}
}

// Interrupt closes the current observation while keeping the run claim active.
func (s *RunSession) Interrupt(res RunResult) {
	s.once.Do(func() {
		if s.endRun != nil {
			s.endRun(s.Meta.EndObservation(res))
		}
	})
}

// Finish closes the run observation and records the terminal state in the journal.
// Calling Finish more than once is a no-op.
func (s *RunSession) Finish(ctx context.Context, res RunResult) error {
	var err error
	s.once.Do(func() {
		if s.endRun != nil {
			s.endRun(s.Meta.EndObservation(res))
		}
		if s.journal != nil {
			var uerr error
			if !res.Usage.IsZero() {
				if rec, ok := s.journal.(UsageRecorder); ok {
					if rerr := rec.RecordRunUsage(ctx, s.Meta.RunID, res.Usage); rerr != nil {
						uerr = fmt.Errorf("record run usage %s: %w", s.Meta.RunID, rerr)
					}
				}
			}
			var ferr error
			if werr := s.journal.FinishRun(ctx, s.Meta.RunID, res.State, res.Outcome, res.Note); werr != nil {
				ferr = fmt.Errorf("finish run %s: %w", s.Meta.RunID, werr)
			}
			err = errors.Join(ferr, uerr)
		}
	})
	return err
}
