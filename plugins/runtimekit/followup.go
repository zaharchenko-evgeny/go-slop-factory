package runtimekit

import (
	"context"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// TaskWorkSurface is an optional Surface capability that runs ad-hoc agent follow-ups and
// commands inside a task's configured executor (host worktree, Docker container, or sandbox), and
// stops a task's active runs from outside the driver.
type TaskWorkSurface interface {
	core.Surface
	FollowupTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts FollowupOpts) (FollowupResult, error)
	ExecTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts ExecOpts) (ExecResult, error)
	CancelTaskRuns(ctx context.Context, def core.Definition, eff core.Effect, facts core.Facts) error
}

// FollowupOpts configures one ad-hoc follow-up agent run for a task.
type FollowupOpts struct {
	Environment string
	Prompt      string
	Node        string
	Agent       string
	Branch      string
	Resume      *bool // nil defaults to true when the executor preserves workspace/session state
	SessionID   string
	Push        bool
	Outcome     string
	OutcomeNote string
}

// FollowupResult reports the outcome of FollowupTask.
type FollowupResult struct {
	RunID       core.RunID       `json:"run_id"`
	Tracker     string           `json:"tracker"`
	TaskID      string           `json:"task_id"`
	Environment string           `json:"environment"`
	Node        string           `json:"node,omitempty"`
	Agent       string           `json:"agent"`
	Model       string           `json:"model,omitempty"`
	Harness     string           `json:"harness"`
	Executor    string           `json:"executor"`
	Branch      string           `json:"branch,omitempty"`
	Container   string           `json:"container,omitempty"`
	SessionID   string           `json:"session_id,omitempty"`
	Resumed     bool             `json:"resumed,omitempty"`
	State       core.RunState    `json:"state"`
	ExitCode    int              `json:"exit_code"`
	Stdout      string           `json:"stdout,omitempty"`
	Stderr      string           `json:"stderr,omitempty"`
	LogPath     string           `json:"log_path,omitempty"`
	Usage       core.RunUsage    `json:"usage,omitempty"`
	Pushed      bool             `json:"pushed,omitempty"`
	HeadSHA     string           `json:"head_sha,omitempty"`
	Tick        *core.TickResult `json:"tick,omitempty"`
	Queued      bool             `json:"queued,omitempty"`
}

// ExecOpts configures one ad-hoc command execution inside a task's executor workspace.
type ExecOpts struct {
	Environment string
	Branch      string
	Command     []string
	Push        bool
}

// ExecResult reports the outcome of ExecTask.
type ExecResult struct {
	RunID       core.RunID `json:"run_id"`
	Tracker     string     `json:"tracker"`
	TaskID      string     `json:"task_id"`
	Environment string     `json:"environment"`
	Executor    string     `json:"executor"`
	Branch      string     `json:"branch,omitempty"`
	WorkDir     string     `json:"work_dir,omitempty"`
	Container   string     `json:"container,omitempty"`
	ExitCode    int        `json:"exit_code"`
	Stdout      string     `json:"stdout,omitempty"`
	Stderr      string     `json:"stderr,omitempty"`
	LogPath     string     `json:"log_path,omitempty"`
	Pushed      bool       `json:"pushed,omitempty"`
	HeadSHA     string     `json:"head_sha,omitempty"`
}
