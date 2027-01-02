package runtimekit

import (
	"context"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// RunRecord is one stored run.
type RunRecord struct {
	RunID       core.RunID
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
	Version     string // version of the definition the run worked by
	StartKey    string // key of the run.start effect that launched the run
	State       core.RunState
	ExternalID  string
	SessionID   string // agent session, resumed by `factory task followup`
	Branch      string // branch the run worked on, reused by later task work
	StartedAt   time.Time
	FinishedAt  time.Time // zero while active
	Outcome     string
	Note        string
	Usage       core.RunUsage
}

// Active reports whether the run still occupies its task.
func (r RunRecord) Active() bool {
	return r.State == core.RunStatePending || r.State == core.RunStateRunning
}

// RunUpdate is a change to an active run.
type RunUpdate struct {
	State      core.RunState
	ExternalID string
	SessionID  string
	Branch     string
}

// RunCounts counts the runs of one task that were not cancelled.
type RunCounts struct {
	Total  int
	ByNode map[string]int
}

// RunStore is the durable record of agent runs. A surface that runs agents needs one; a surface
// that only decides events does not. Implementations must be safe for concurrent use.
type RunStore interface {
	// ClaimRun inserts rec unless its (task, node) already has an active run or a run that was
	// neither cancelled nor lost holds rec.StartKey; reports whether it claimed.
	ClaimRun(ctx context.Context, rec RunRecord) (bool, error)
	UpdateRun(ctx context.Context, id core.RunID, update RunUpdate) error
	FinishRun(ctx context.Context, id core.RunID, st core.RunState, outcome, note string) error
	// GetRun returns the run or core.ErrNotFound.
	GetRun(ctx context.Context, id core.RunID) (RunRecord, error)
	// ListRuns returns the most recent runs first; limit <= 0 means 100.
	ListRuns(ctx context.Context, limit int) ([]RunRecord, error)
	// ListActiveRuns returns pending and running runs, oldest first.
	ListActiveRuns(ctx context.Context) ([]RunRecord, error)
	CountRuns(ctx context.Context, task core.TaskRef) (RunCounts, error)
}

// UsageRecorder is optionally implemented by a RunStore that persists RunUsage for a finished run.
type UsageRecorder interface {
	RecordRunUsage(ctx context.Context, id core.RunID, usage core.RunUsage) error
}

// RunIdentity is the resolved agent, model, and harness for one workflow node.
type RunIdentity struct {
	Agent   string
	Model   string
	Harness string
}

// ResolveRunIdentity resolves a node's agent, model, and harness using one shared precedence rule:
// agent.harness -> surfaceHarness -> defaults.harness.
func ResolveRunIdentity(def core.Definition, surfaceHarness, nodeName string) RunIdentity {
	d := Config(def)
	node := def.Workflow.Nodes[nodeName]
	ag := d.Agents[node.Agent]
	harness := ag.Harness
	if harness == "" {
		harness = surfaceHarness
	}
	if harness == "" {
		harness = d.Defaults.Harness
	}
	return RunIdentity{
		Agent:   node.Agent,
		Model:   d.ResolveModel(ag.Model),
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
