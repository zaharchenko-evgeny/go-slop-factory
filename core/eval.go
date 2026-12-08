package core

import (
	"context"
	"time"
)

// EvalTaskSpec describes one factory ticket exported as an evaluation task.
type EvalTaskSpec struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Instruction string `json:"instruction"`
	RepoURL     string `json:"repo_url,omitempty"`
	BaseCommit  string `json:"base_commit,omitempty"`
	FixRounds   int    `json:"fix_rounds,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	TestScript  string `json:"test_script,omitempty"`
}

// EvalRunRequest configures one evaluation run against a suite directory.
type EvalRunRequest struct {
	FactoryName string `json:"factory_name,omitempty"`
	FactoryDir  string `json:"factory_dir,omitempty"`
	SuiteDir    string `json:"suite_dir"`
	Candidate   string `json:"candidate"`
	Baseline    string `json:"baseline,omitempty"`
	Node        string `json:"node,omitempty"`
	Model       string `json:"model,omitempty"`
	OutputDir   string `json:"output_dir,omitempty"`
	DryRun      bool   `json:"dry_run,omitempty"`
}

// EvalTaskResult holds the outcome of one evaluated task.
type EvalTaskResult struct {
	TaskID   string        `json:"task_id"`
	Passed   bool          `json:"passed"`
	Reward   float64       `json:"reward"`
	CostUSD  float64       `json:"cost_usd,omitempty"`
	Duration time.Duration `json:"duration_ns,omitempty"`
	Error    string        `json:"error,omitempty"`
}

// EvalReport summarizes a single evaluation suite run.
type EvalReport struct {
	Evaluator string           `json:"evaluator"`
	Suite     string           `json:"suite"`
	Candidate string           `json:"candidate"`
	Command   []string         `json:"command,omitempty"`
	Tasks     []EvalTaskResult `json:"tasks"`
	Passed    int              `json:"passed"`
	Total     int              `json:"total"`
	PassRate  float64          `json:"pass_rate"`
	CostUSD   float64          `json:"cost_usd,omitempty"`
	Duration  time.Duration    `json:"duration_ns,omitempty"`
	JobDir    string           `json:"job_dir,omitempty"`
	DryRun    bool             `json:"dry_run,omitempty"`
	At        time.Time        `json:"at"`
}

// EvalComparison compares a candidate evaluation report against a baseline report.
type EvalComparison struct {
	Baseline  EvalReport `json:"baseline"`
	Candidate EvalReport `json:"candidate"`
	DeltaRate float64    `json:"delta_rate"`
	DeltaCost float64    `json:"delta_cost_usd"`
	Regressed []string   `json:"regressed,omitempty"`
	Improved  []string   `json:"improved,omitempty"`
	Verdict   string     `json:"verdict"` // "pass", "regress", "neutral"
}

// Evaluator exports tasks, runs evaluation suites, and compares reports.
type Evaluator interface {
	Name() string
	ExportTasks(ctx context.Context, outDir string, tasks []EvalTaskSpec) ([]string, error)
	Run(ctx context.Context, req EvalRunRequest) (EvalReport, error)
	Compare(baseline, candidate EvalReport) EvalComparison
}
