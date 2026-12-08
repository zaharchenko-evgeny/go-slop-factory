package core

import (
	"fmt"
	"strings"
	"time"
)

// Standard event kinds emitted by sources, surfaces, and the engine loop.
const (
	EventStageChanged = "stage.changed"
	EventLabelAdded   = "label.added"
	EventPROpened     = "pr.opened"
	EventPRPush       = "pr.pushed"
	EventPRReviewed   = "pr.reviewed"
	EventPRMerged     = "pr.merged"
	EventCIUpdated    = "ci.updated"
	EventRunFinished  = "run.finished"
	EventRunLost      = "run.lost"
	EventScheduleTick = "schedule.tick"
	EventWebhook      = "webhook"
	EventTicketClosed = "ticket.closed"
	EventHumanComment = "comment.by_person"
	EventManual       = "manual"
)

// Standard effect kinds produced by Decide and applied by Tracker, VCS, Surface, or EffectHandlers.
const (
	EffectStageSet           = "stage.set"
	EffectLabelSet           = "label.set"
	EffectLabelUnset         = "label.unset"
	EffectFieldSet           = "field.set"
	EffectCommentPut         = "comment.put"
	EffectCommentUpsert      = "comment.upsert"
	EffectAssign             = "assign"
	EffectIssueCreate        = "issue.create"
	EffectLessonRecord       = "lesson.record"
	EffectBlockerPark        = "blocker.park"
	EffectPROpen             = "pr.open"
	EffectReviewPut          = "review.put"
	EffectPRRequestReviewers = "pr.request_reviewers"
	EffectPRMirrorStage      = "pr.mirror_stage"
	EffectBranchUpdate       = "branch.update"
	EffectMerge              = "merge"
	EffectRunStart           = "run.start"
	EffectRunCancel          = "run.cancel"
	EffectNotify             = "notify"
	EffectLogPut             = "log.put"
)

// TaskRef uniquely identifies a task inside one named tracker.
type TaskRef struct {
	Tracker string `json:"tracker" yaml:"tracker"`
	ID      string `json:"id" yaml:"id"`
}

func (t TaskRef) String() string {
	if t.Tracker == "" {
		return t.ID
	}
	return t.Tracker + ":" + t.ID
}

// Ref identifies the target of an Effect (a task, pull request, repository, or environment).
type Ref struct {
	Kind    string `json:"kind" yaml:"kind"` // "task", "pr", "repo", "env", "run"
	Tracker string `json:"tracker,omitempty" yaml:"tracker,omitempty"`
	Repo    string `json:"repo,omitempty" yaml:"repo,omitempty"`
	ID      string `json:"id,omitempty" yaml:"id,omitempty"`
	Branch  string `json:"branch,omitempty" yaml:"branch,omitempty"`
}

// Event is a wake hint for the core. State is always re-read fresh from fact providers.
type Event struct {
	Key         string         `json:"key"`
	Kind        string         `json:"kind"`
	Environment string         `json:"environment,omitempty"`
	Task        TaskRef        `json:"task,omitempty"`
	Data        map[string]any `json:"data,omitempty"`
	At          time.Time      `json:"at"`
}

// Comment represents a tracker or PR comment.
type Comment struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	IsBot     bool      `json:"is_bot"`
	Body      string    `json:"body"`
	Slot      string    `json:"slot,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// StageTransition records one historical stage change from the tracker.
type StageTransition struct {
	Stage string    `json:"stage"`
	At    time.Time `json:"at"`
	By    string    `json:"by,omitempty"`
}

// Review records a code review pinned to a commit head and focus.
type Review struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	IsBot     bool      `json:"is_bot"`
	Verdict   string    `json:"verdict"` // "approve", "request_changes", "comment"
	Focus     string    `json:"focus,omitempty"`
	Head      string    `json:"head"`
	Body      string    `json:"body,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// TaskFacts holds fresh state read from a Tracker.
type TaskFacts struct {
	ID                       string            `json:"id"`
	Tracker                  string            `json:"tracker"`
	Title                    string            `json:"title"`
	Body                     string            `json:"body"`
	Stage                    string            `json:"stage"`
	State                    string            `json:"state"` // native tracker state, e.g. "Won't fix"
	Labels                   []string          `json:"labels"`
	Fields                   map[string]string `json:"fields"`
	Assignee                 string            `json:"assignee"`
	BlockersClosed           bool              `json:"blockers_closed"`
	ChildrenClosed           bool              `json:"children_closed"`
	Comments                 []Comment         `json:"comments"`
	LastHumanCommentAfterBot bool              `json:"last_human_comment_after_bot"`
	StageSince               time.Time         `json:"stage_since"`
	StageAttempts            int               `json:"stage_attempts"`
	History                  []StageTransition `json:"history"`
	Closed                   bool              `json:"closed"`
	URL                      string            `json:"url"`
}

// HasLabel reports whether the task carries exact label l.
func (t TaskFacts) HasLabel(l string) bool {
	for _, existing := range t.Labels {
		if existing == l {
			return true
		}
	}
	return false
}

// PRFacts holds fresh pull request state read from a VCS host.
type PRFacts struct {
	Number                    int      `json:"number"`
	Repo                      string   `json:"repo"`
	Branch                    string   `json:"branch"`
	Head                      string   `json:"head"`
	Base                      string   `json:"base"`
	Author                    string   `json:"author"`
	CI                        string   `json:"ci"` // "green", "red", "pending", "none"
	Reviews                   []Review `json:"reviews"`
	ApprovedAtHead            bool     `json:"approved_at_head"`
	ChangesRequestedAtHead    bool     `json:"changes_requested_at_head"`
	ProductChanged            bool     `json:"product_changed"`
	Conflicting               bool     `json:"conflicting"`
	Behind                    bool     `json:"behind"`
	Merged                    bool     `json:"merged"`
	ExternalReviewWaitExpired bool     `json:"external_review_wait_expired"`
	URL                       string   `json:"url"`
}

// Lesson is an actionable takeaway emitted by an agent run for the knowledge base.
type Lesson struct {
	Scope    string `json:"scope" yaml:"scope"` // "project", "factory", "engine"
	Target   string `json:"target" yaml:"target"`
	Text     string `json:"text" yaml:"text"`
	Evidence string `json:"evidence,omitempty" yaml:"evidence,omitempty"`
}

// ChildIssueSpec describes a split child or follow-up ticket to create.
type ChildIssueSpec struct {
	Title  string            `json:"title" yaml:"title"`
	Body   string            `json:"body" yaml:"body"`
	Repo   string            `json:"repo,omitempty" yaml:"repo,omitempty"`
	Labels []string          `json:"labels,omitempty" yaml:"labels,omitempty"`
	Fields map[string]string `json:"fields,omitempty" yaml:"fields,omitempty"`
}

// OutcomeReport is written by an agent via `factory outcome` (or the local MCP tool) into FACTORY_OUT.
type OutcomeReport struct {
	Node         string           `json:"node"`
	Outcome      string           `json:"outcome"`
	LaunchStage  string           `json:"launch_stage,omitempty"`
	Note         string           `json:"note,omitempty"`
	Summary      string           `json:"summary,omitempty"`
	Reason       string           `json:"reason,omitempty"`
	Verdict      string           `json:"verdict,omitempty"`
	Questions    string           `json:"questions,omitempty"`
	Walkthrough  string           `json:"walkthrough,omitempty"`
	Message      string           `json:"message,omitempty"`
	FailingCheck string           `json:"failing_check,omitempty"`
	SizeEstimate int              `json:"size_estimate,omitempty"`
	Reviewers    []string         `json:"reviewers,omitempty"`
	Children     []ChildIssueSpec `json:"children,omitempty"`
	Lessons      []Lesson         `json:"lessons,omitempty"`
	Data         map[string]any   `json:"data,omitempty"`
}

// ToRunFacts maps a reported outcome to the run facts rules evaluate.
func (r OutcomeReport) ToRunFacts() *RunFacts {
	return &RunFacts{
		Node: r.Node, Outcome: r.Outcome, Note: r.Note, Summary: r.Summary, Reason: r.Reason,
		Verdict: r.Verdict, Questions: r.Questions, Walkthrough: r.Walkthrough, Message: r.Message,
		FailingCheck: r.FailingCheck, SizeEstimate: r.SizeEstimate, Reviewers: r.Reviewers,
		Children: r.Children, Lessons: r.Lessons,
	}
}

// RunFacts holds execution history and the latest run outcome for a task.
type RunFacts struct {
	ActiveRunID  string           `json:"active_run_id"`
	Node         string           `json:"node"`
	Outcome      string           `json:"outcome"`
	Note         string           `json:"note"`
	Summary      string           `json:"summary"`
	Reason       string           `json:"reason"`
	Verdict      string           `json:"verdict"`
	Questions    string           `json:"questions"`
	Walkthrough  string           `json:"walkthrough"`
	Message      string           `json:"message"`
	FailingCheck string           `json:"failing_check"`
	SizeEstimate int              `json:"size_estimate"`
	Reviewers    []string         `json:"reviewers"`
	Children     []ChildIssueSpec `json:"children"`
	Lessons      []Lesson         `json:"lessons"`
	FixRounds    int              `json:"fix_rounds"`
	AgentRuns    int              `json:"agent_runs"`
	CostUSD      float64          `json:"cost_usd,omitempty"`
}

// EnvFacts holds environment context evaluated by rules.
type EnvFacts struct {
	Name      string `json:"name"`
	WriteRepo string `json:"write_repo"`
	CIMode    string `json:"ci_mode"` // "checks", "workflow", "none"
	MainRed   bool   `json:"main_red"`
}

// Facts is the complete, freshly-read state passed to Decide.
type Facts struct {
	Task   TaskFacts      `json:"task"`
	PR     *PRFacts       `json:"pr,omitempty"`
	Run    *RunFacts      `json:"run,omitempty"`
	Env    EnvFacts       `json:"env"`
	Extras map[string]any `json:"extras,omitempty"`
}

// Effect is a single idempotent state mutation decided by Decide.
type Effect struct {
	Key    string         `json:"key"`
	Kind   string         `json:"kind"`
	Target Ref            `json:"target"`
	Args   map[string]any `json:"args,omitempty"`
	Expect map[string]any `json:"expect,omitempty"`
}

// EffectKey builds a stable natural idempotency key from non-empty parts.
func EffectKey(parts ...string) string {
	clean := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			clean = append(clean, p)
		}
	}
	return strings.Join(clean, ":")
}

// RunID identifies a single agent execution across worktrees, containers, and logs.
type RunID string

// RunState describes the lifecycle state of an executor run.
type RunState string

const (
	RunStatePending   RunState = "pending"
	RunStateRunning   RunState = "running"
	RunStateSucceeded RunState = "succeeded"
	RunStateFailed    RunState = "failed"
	RunStateCancelled RunState = "cancelled"
	RunStateLost      RunState = "lost"
)

// Slugify turns a title or ID into a git-branch-safe slug.
func Slugify(s string, maxLen int) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlnum {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if maxLen > 0 && b.Len() >= maxLen {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "task"
	}
	return out
}

// FormatBranch expands a branch_pattern template such as "ez/factory/{ticket}-{slug}".
func FormatBranch(pattern, ticketID, title string) string {
	return FormatNodeBranch(pattern, ticketID, title, "")
}

// FormatNodeBranch expands a branch_pattern template including an optional {node} placeholder.
func FormatNodeBranch(pattern, ticketID, title, node string) string {
	if pattern == "" {
		pattern = "factory/{ticket}-{slug}"
	}
	slug := Slugify(title, 32)
	safeTicket := Slugify(ticketID, 40)
	safeNode := ""
	if node != "" {
		safeNode = Slugify(node, 40)
	}
	r := strings.NewReplacer(
		"{ticket}", safeTicket,
		"{id}", safeTicket,
		"{slug}", slug,
		"{node}", safeNode,
	)
	return r.Replace(pattern)
}

var effectToEvent = map[string]string{
	EffectStageSet:     EventStageChanged,
	EffectLabelSet:     EventLabelAdded,
	EffectReviewPut:    EventPRReviewed,
	EffectMerge:        EventPRMerged,
	EffectPROpen:       EventPRPush,
	EffectBranchUpdate: EventPRPush,
}

// DerivedEvents maps applied effects to the follow-up domain events they cause, in order.
// Distinct labels each produce a label.added event; other kinds deduplicate per batch.
func DerivedEvents(envName string, task TaskRef, applied []Effect, at time.Time) []Event {
	var out []Event
	seen := map[string]int{}
	for _, eff := range applied {
		kind, ok := effectToEvent[eff.Kind]
		if !ok {
			continue
		}
		dedupKey := kind
		if eff.Kind == EffectLabelSet {
			dedupKey = kind + ":" + fmt.Sprint(eff.Args["value"])
		}
		if idx, dup := seen[dedupKey]; dup {
			out[idx].Key = EffectKey("derived", kind, envName, task.Tracker, task.ID, eff.Key)
			continue
		}
		data := map[string]any{}
		switch eff.Kind {
		case EffectStageSet:
			if v, ok := eff.Args["value"]; ok {
				data["stage"] = v
			}
		case EffectLabelSet:
			if v, ok := eff.Args["value"]; ok {
				data["label"] = v
			}
		case EffectReviewPut:
			if v, ok := eff.Args["verdict"]; ok {
				data["verdict"] = v
			}
			if v, ok := eff.Args["focus"]; ok {
				data["focus"] = v
			}
		}
		seen[dedupKey] = len(out)
		out = append(out, Event{
			Key:         EffectKey("derived", kind, envName, task.Tracker, task.ID, eff.Key),
			Kind:        kind,
			Environment: envName,
			Task:        task,
			Data:        data,
			At:          at,
		})
	}
	return out
}

// PreconditionError indicates an optimistic Expect check failed (e.g., PR head moved).
type PreconditionError struct {
	EffectKey string
	Field     string
	Want      any
	Got       any
}

func (e *PreconditionError) Error() string {
	return fmt.Sprintf("precondition failed for %s on %s: want %v, got %v", e.EffectKey, e.Field, e.Want, e.Got)
}
