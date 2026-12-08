package core

import (
	"context"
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
	State       RunState
	ExternalID  string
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

// NodeFixRounds returns how many retries of node have occurred for (tracker, taskID) beyond the first run.
func NodeFixRounds(runs []RunRecord, tracker, taskID, node string) int {
	sameNode := 0
	for _, r := range runs {
		if r.Tracker == tracker && r.TaskID == taskID && r.Node == node {
			sameNode++
		}
	}
	if sameNode <= 1 {
		return 0
	}
	return sameNode - 1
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

// Journal is the durable record of runs, accepted events and pending effects.
type Journal interface {
	OutboxStore
	// ClaimRun inserts rec unless its (task, node) already has an active run; reports whether it claimed.
	ClaimRun(ctx context.Context, rec RunRecord) (bool, error)
	UpdateRunState(ctx context.Context, id RunID, st RunState, externalID string) error
	FinishRun(ctx context.Context, id RunID, st RunState, outcome, note string) error
	// GetRun returns the run or ErrNotFound.
	GetRun(ctx context.Context, id RunID) (RunRecord, error)
	// ListRuns returns the most recent runs first; limit <= 0 means 100.
	ListRuns(ctx context.Context, limit int) ([]RunRecord, error)
	// ListActiveRuns returns pending and running runs, oldest first.
	ListActiveRuns(ctx context.Context) ([]RunRecord, error)
	// AcceptEvent records the event; false means the key was seen before.
	AcceptEvent(ctx context.Context, ev Event) (bool, error)
	PendingEffects(ctx context.Context) ([]Effect, error)
	Close() error
}
