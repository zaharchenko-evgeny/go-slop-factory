package ui

import (
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

type EnvInfo struct {
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Tracker     string            `json:"tracker"`
	VCS         string            `json:"vcs,omitempty"`
	Scope       map[string]string `json:"scope,omitempty"`
	Repos       []string          `json:"repos"`
	WriteRepo   string            `json:"write_repo,omitempty"`
	WriteRepos  []string          `json:"write_repos,omitempty"`
}

type StageInfo struct {
	Name           string           `json:"name"`
	Kind           string           `json:"kind"`
	Owner          string           `json:"owner,omitempty"`
	TimeoutMinutes float64          `json:"timeout_minutes,omitempty"`
	Wait           string           `json:"wait,omitempty"`
	NextStates     []NextTransition `json:"next_states,omitempty"`
}

type NodeInfo struct {
	Name         string   `json:"name"`
	Agent        string   `json:"agent"`
	Human        bool     `json:"human,omitempty"`
	Environments []string `json:"environments"`
	On           []string `json:"on"`
	After        []string `json:"after,omitempty"`
	When         string   `json:"when,omitempty"`
	Output       string   `json:"output,omitempty"`
	Outcomes     []string `json:"outcomes"`
	Actions      []string `json:"actions,omitempty"`
}

type RuleInfo struct {
	ID           string   `json:"id"`
	On           []string `json:"on"`
	When         string   `json:"when,omitempty"`
	Environments []string `json:"environments,omitempty"`
}

// Edge connects stages, nodes and rules: "owns" (stage -> node), "sets" (node/rule -> stage).
type Edge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Kind  string `json:"kind"`
	Label string `json:"label,omitempty"`
}

type WorkflowInfo struct {
	Nodes []NodeInfo `json:"nodes"`
	Rules []RuleInfo `json:"rules"`
	Edges []Edge     `json:"edges"`
}

// FactoryInfo is the /api/factory payload.
type FactoryInfo struct {
	Name         string       `json:"name"`
	Description  string       `json:"description,omitempty"`
	Surface      string       `json:"surface"`
	Owner        string       `json:"owner,omitempty"`
	Environments []EnvInfo    `json:"environments"`
	Stages       []StageInfo  `json:"stages"`
	Workflow     WorkflowInfo `json:"workflow"`
	ActiveRuns   int          `json:"active_runs"`
}

type PRSummary struct {
	Number int    `json:"number"`
	CI     string `json:"ci"`
	Head   string `json:"head"`
	URL    string `json:"url"`
}

type TaskCard struct {
	Tracker         string     `json:"tracker"`
	ID              string     `json:"id"`
	Environment     string     `json:"environment"`
	Title           string     `json:"title"`
	Stage           string     `json:"stage"`
	Labels          []string   `json:"labels"`
	Assignee        string     `json:"assignee,omitempty"`
	URL             string     `json:"url,omitempty"`
	StageSince      *time.Time `json:"stage_since,omitempty"`
	StageAgeMinutes float64    `json:"stage_age_minutes"`
	TimeoutMinutes  float64    `json:"timeout_minutes,omitempty"`
	Overdue         bool       `json:"overdue"`
	NeedsReply      bool       `json:"needs_reply,omitempty"` // a comment of a person ends one of the waits
	WaitingOn       []Wait     `json:"waiting_on,omitempty"`
	PR              *PRSummary `json:"pr,omitempty"`
	CostUSD         float64    `json:"cost_usd,omitempty"`
}

type StageGroup struct {
	Stage string     `json:"stage"`
	Kind  string     `json:"kind"`
	Tasks []TaskCard `json:"tasks"`
}

// TasksInfo is the /api/tasks payload.
type TasksInfo struct {
	Stages  []StageGroup `json:"stages"`
	Total   int          `json:"total"`
	Overdue int          `json:"overdue"`
	Errors  []string     `json:"errors"`
	CostUSD float64      `json:"cost_usd,omitempty"`
}

type RunView struct {
	RunID       string        `json:"run_id"`
	Environment string        `json:"environment"`
	Tracker     string        `json:"tracker"`
	TaskID      string        `json:"task_id"`
	Node        string        `json:"node"`
	Agent       string        `json:"agent,omitempty"`
	Model       string        `json:"model,omitempty"`
	Harness     string        `json:"harness,omitempty"`
	Executor    string        `json:"executor"`
	State       string        `json:"state"`
	StartedAt   time.Time     `json:"started_at"`
	FinishedAt  *time.Time    `json:"finished_at,omitempty"`
	Outcome     string        `json:"outcome"`
	Note        string        `json:"note"`
	Usage       core.RunUsage `json:"usage,omitempty"`
}

// TaskDetail is the /api/tasks/{tracker}/{id} payload.
type TaskDetail struct {
	Task     core.TaskFacts               `json:"task"`
	Labels   []string                     `json:"labels"`
	Body     string                       `json:"body,omitempty"`
	PR       *vcs.PRFacts                 `json:"pr,omitempty"`
	History  []trackerkit.StageTransition `json:"history"`
	Comments []trackerkit.Comment         `json:"comments"`
	Runs     []RunView                    `json:"runs"`
	// WaitingOn is empty on a final stage.
	WaitingOn []Wait `json:"waiting_on,omitempty"`
}

// FactoryEntry is one row of /api/factories.
type FactoryEntry struct {
	Name       string     `json:"name"`
	Owner      string     `json:"owner"`
	Current    bool       `json:"current"`
	Runs       int        `json:"runs"`
	ActiveRuns int        `json:"active_runs"`
	LastRunAt  *time.Time `json:"last_run_at,omitempty"`
}

// SnapshotData is everything the static UI needs, collected at one moment.
type SnapshotData struct {
	GeneratedAt time.Time             `json:"generated_at"`
	Factory     FactoryInfo           `json:"factory"`
	Tasks       TasksInfo             `json:"tasks"`
	Details     map[string]TaskDetail `json:"details"` // key "tracker/id"
	Runs        []RunView             `json:"runs"`
	Factories   []FactoryEntry        `json:"factories"`
}
