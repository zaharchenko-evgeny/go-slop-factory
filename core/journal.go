package core

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ErrNotFound is returned by a Journal when a run does not exist.
var ErrNotFound = errors.New("not found")

// RunRecord is one journaled run.
type RunRecord struct {
	RunID       RunID
	Factory     string
	Environment string
	Tracker     string
	TaskID      string
	Stage       string
	Node        string
	Agent       string
	Model       string
	Harness     string
	Executor    string
	StartKey    string // key of the run.start effect that launched the run
	State       RunState
	ExternalID  string
	Recovery    *RunRecovery
	Completion  *RunCompletion
	StartedAt   time.Time
	FinishedAt  time.Time // zero while active
	Outcome     string
	Note        string
	Usage       RunUsage
}

// Active reports whether the run still occupies its task.
func (r RunRecord) Active() bool {
	return r.State == RunStatePending || r.State == RunStateRunning
}

// RunRecovery is the checkpoint for reopening a run's original workspace.
type RunRecovery struct {
	SessionID      string `json:"session_id,omitempty"`
	Branch         string `json:"branch,omitempty"`
	DefinitionHash string `json:"definition_hash,omitempty"`
}

// RunCompletion records durable output of a finished run before publication completes.
type RunCompletion struct {
	State           RunState        `json:"state"`
	Outcome         string          `json:"outcome,omitempty"`
	Note            string          `json:"note,omitempty"`
	Usage           RunUsage        `json:"usage,omitempty"`
	Delivery        Delivery        `json:"delivery"`
	PublishData     json.RawMessage `json:"publish_data,omitempty"`
	PublishAttempts int             `json:"publish_attempts,omitempty"`
	LastPublishErr  string          `json:"last_publish_err,omitempty"`
}

type RunUpdate struct {
	State      RunState
	ExternalID string
	Recovery   *RunRecovery
}

// RunCounts counts the runs of one task that were not cancelled.
type RunCounts struct {
	Total  int
	ByNode map[string]int
}

// RunIdentity is the resolved agent, model, and harness for one workflow node.
type RunIdentity struct {
	Agent   string
	Model   string
	Harness string
}

// ResolveRunIdentity resolves a node's agent, model, and harness using one shared precedence rule:
// agent.harness -> surfaceHarness -> defaults.harness.
func ResolveRunIdentity(def Definition, surfaceHarness, nodeName string) RunIdentity {
	node := def.Workflow.Nodes[nodeName]
	ag := def.Factory.Agents[node.Agent]
	harness := ag.Harness
	if harness == "" {
		harness = surfaceHarness
	}
	if harness == "" {
		harness = def.Factory.Defaults.Harness
	}
	return RunIdentity{
		Agent:   node.Agent,
		Model:   def.Factory.ResolveModel(ag.Model),
		Harness: harness,
	}
}

// TaskFixRounds sums per-node retry counts (runs beyond the first per node) for finished runs of one task.
func TaskFixRounds(runs []RunRecord, tracker, taskID string) int {
	byNode := map[string]int{}
	for _, r := range runs {
		if r.Tracker == tracker && r.TaskID == taskID && !r.Active() && r.Node != "" {
			byNode[r.Node]++
		}
	}
	total := 0
	for _, n := range byNode {
		if n > 1 {
			total += n - 1
		}
	}
	return total
}

// JournalConfig configures a journal plugin instance.
type JournalConfig struct {
	Path  string         // storage location; ignored by stateless journals
	Extra map[string]any // plugin-specific options
}

// Delivery is one durable event as the journal stores it: the event and the run facts it is decided with.
type Delivery struct {
	Event Event     `json:"event"`
	Run   *RunFacts `json:"run,omitempty"`
}

// EffectLedger records, for one durable delivery, the effects each tick of its chain decided and
// the effects applied. The delivery is named by its root event key, a tick by its environment and
// event key.
type EffectLedger interface {
	EffectApplied(ctx context.Context, eventKey, effectKey string) (bool, error)
	MarkEffectApplied(ctx context.Context, eventKey, effectKey string) error
	// Decision returns the effects stored for tick of delivery root; ok is false when none are.
	Decision(ctx context.Context, root, tick string) (effects []Effect, ok bool, err error)
	// StoreDecision replaces the effects stored for tick of root. No effects deletes them.
	StoreDecision(ctx context.Context, root, tick string, effects []Effect) error
}

// Journal is the durable record of runs, accepted events and the effects decided and applied for them.
type Journal interface {
	EffectLedger
	// ClaimRun inserts rec unless its (task, node) already has an active run or a run that was
	// neither cancelled nor lost holds rec.StartKey; reports whether it claimed.
	ClaimRun(ctx context.Context, rec RunRecord) (bool, error)
	UpdateRun(ctx context.Context, id RunID, update RunUpdate) error
	FinishRun(ctx context.Context, id RunID, st RunState, outcome, note string) error
	// ClaimRunCompletion persists a pending completion if the run is still active and has none.
	ClaimRunCompletion(ctx context.Context, id RunID, c RunCompletion) (bool, error)
	// UpdateRunCompletion replaces an already-claimed completion for id.
	UpdateRunCompletion(ctx context.Context, id RunID, c RunCompletion) error
	// ClearRunCompletion deletes any pending completion for id.
	ClearRunCompletion(ctx context.Context, id RunID) error
	// ListPendingCompletions returns runs that hold an unfinished RunCompletion, oldest first.
	ListPendingCompletions(ctx context.Context) ([]RunRecord, error)
	// GetRun returns the run or ErrNotFound.
	GetRun(ctx context.Context, id RunID) (RunRecord, error)
	// ListRuns returns the most recent runs first; limit <= 0 means 100.
	ListRuns(ctx context.Context, limit int) ([]RunRecord, error)
	// ListActiveRuns returns pending and running runs, oldest first.
	ListActiveRuns(ctx context.Context) ([]RunRecord, error)
	CountRuns(ctx context.Context, task TaskRef) (RunCounts, error)
	// AcceptEvent stores d as pending; fresh is false when its key was accepted before.
	AcceptEvent(ctx context.Context, d Delivery) (fresh bool, err error)
	// CompleteEvent marks the event done and deletes its stored decisions.
	CompleteEvent(ctx context.Context, key string) error
	// FailEvent records one failed attempt; the attempt that reaches maxAttempts retires the event
	// and deletes its stored decisions.
	FailEvent(ctx context.Context, key, reason string, maxAttempts int) (retired bool, err error)
	// PendingEvents returns accepted events that are neither complete nor retired, oldest first.
	PendingEvents(ctx context.Context) ([]Delivery, error)
	// Durable reports whether what the journal stores outlives the process.
	Durable() bool
	Close() error
}
