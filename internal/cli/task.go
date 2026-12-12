package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const localLeaseLabel = "factory:local"

// CreatedTaskView is one item in `factory task submit --json`.
type CreatedTaskView struct {
	Tracker string `json:"tracker"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	Stage   string `json:"stage"`
	URL     string `json:"url,omitempty"`
}

// SubmitResult is the JSON payload of `factory task submit`.
type SubmitResult struct {
	Created []CreatedTaskView `json:"created"`
}

// TaskShowView extends ui.TaskDetail with git branch, local checkout path, and dependency edges.
type TaskShowView struct {
	ui.TaskDetail
	Branch   string     `json:"branch,omitempty"`
	WorkDir  string     `json:"work_dir,omitempty"`
	Blockers []TaskEdge `json:"blockers"`
	Children []TaskEdge `json:"children"`
}

// TaskEdge is one dependency ref of a task, resolved to its state.
type TaskEdge struct {
	ID      string `json:"id"`
	Closed  bool   `json:"closed"`
	Missing bool   `json:"missing,omitempty"`
}

// LocalCheckout is the JSON payload of `factory task open`.
type LocalCheckout struct {
	Factory      string            `json:"factory"`
	Environment  string            `json:"environment"`
	Task         core.TaskFacts    `json:"task"`
	PR           *vcs.PRFacts      `json:"pr,omitempty"`
	RootDir      string            `json:"root_dir"`
	WorkDir      string            `json:"work_dir"`
	RepoDirs     map[string]string `json:"repo_dirs"`
	Branch       string            `json:"branch"`
	EligibleNode string            `json:"eligible_node,omitempty"`
	Outcomes     []string          `json:"outcomes,omitempty"`
	LeaseID      string            `json:"lease_id"`
}

// HandbackResult is the JSON payload of `factory task handback`.
type HandbackResult struct {
	Released bool             `json:"released"`
	Pushed   bool             `json:"pushed,omitempty"`
	HeadSHA  string           `json:"head_sha,omitempty"`
	Tick     *core.TickResult `json:"tick,omitempty"`
	Queued   bool             `json:"queued,omitempty"`
}

// ReplyResult is the JSON payload of `factory task reply`.
type ReplyResult struct {
	Tracker     string           `json:"tracker"`
	ID          string           `json:"id"`
	Comment     any              `json:"comment"`
	Tick        *core.TickResult `json:"tick,omitempty"`
	Queued      bool             `json:"queued,omitempty"`
	LimitsReset bool             `json:"limits_reset,omitempty"`
	ResetAt     *time.Time       `json:"reset_at,omitempty"`
}

func (a *App) cmdTask(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	if len(args) == 0 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task <submit|attach|stage|list|show|open|handback|reply|reset-limits|followup|exec> [args]")}
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "submit":
		return a.cmdTaskSubmit(ctx, dir, surfaceOverride, rest, jsonOut)
	case "attach":
		return a.cmdTaskAttach(ctx, dir, surfaceOverride, rest, jsonOut)
	case "stage":
		return a.cmdTaskStage(ctx, dir, surfaceOverride, rest, jsonOut)
	case "list":
		return a.cmdTaskList(ctx, dir, surfaceOverride, rest, jsonOut)
	case "show":
		return a.cmdTaskShow(ctx, dir, surfaceOverride, rest, jsonOut)
	case "open":
		return a.cmdTaskOpen(ctx, dir, surfaceOverride, rest, jsonOut)
	case "handback":
		return a.cmdTaskHandback(ctx, dir, surfaceOverride, rest, jsonOut)
	case "reply":
		return a.cmdTaskReply(ctx, dir, surfaceOverride, rest, jsonOut)
	case "reset-limits":
		return a.cmdTaskResetLimits(ctx, dir, surfaceOverride, rest, jsonOut)
	case "followup":
		return a.cmdTaskFollowup(ctx, dir, surfaceOverride, rest, jsonOut)
	case "exec":
		return a.cmdTaskExec(ctx, dir, surfaceOverride, rest, jsonOut)
	default:
		return &ExitError{Code: 2, Err: fmt.Errorf("unknown task subcommand %q (want submit, attach, stage, list, show, open, handback, reply, reset-limits, followup, exec)", sub)}
	}
}
