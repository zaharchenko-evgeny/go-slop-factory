package core

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"
)

// Engine-owned event kinds. Domain-specific events (PR, CI, labels, comments) live in plugins.
const (
	EventStageChanged = "stage.changed"
	EventRunFinished  = "run.finished"
	EventRunLost      = "run.lost"
	EventScheduleTick = "schedule.tick"
	EventWebhook      = "webhook"
	EventManual       = "manual"
)

// Engine-owned effect kinds. Domain-specific effects live in plugins and register EffectSpecs.
const (
	EffectStageSet  = "stage.set"
	EffectRunStart  = "run.start"
	EffectRunCancel = "run.cancel"
)

// TaskRef uniquely identifies a work item inside one named tracker.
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

// Ref identifies the target of an Effect. Domain plugins attach target-specific attributes in Attrs.
type Ref struct {
	Kind    string            `json:"kind" yaml:"kind"` // e.g. "task", "env", or plugin-defined like "pr"
	Env     string            `json:"env,omitempty" yaml:"env,omitempty"`
	Tracker string            `json:"tracker,omitempty" yaml:"tracker,omitempty"`
	ID      string            `json:"id,omitempty" yaml:"id,omitempty"`
	Attrs   map[string]string `json:"attrs,omitempty" yaml:"attrs,omitempty"`
}

// Attr returns the target attribute k, or "" if absent.
func (r Ref) Attr(k string) string {
	if r.Attrs == nil {
		return ""
	}
	return r.Attrs[k]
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

// TaskFacts holds core stage-machine state for a task plus tracker-specific facts in Data.
type TaskFacts struct {
	ID            string            `json:"id"`
	Tracker       string            `json:"tracker"`
	Title         string            `json:"title,omitempty"`
	Stage         string            `json:"stage"`
	StageSince    time.Time         `json:"stage_since,omitempty"`
	StageAttempts int               `json:"stage_attempts,omitempty"`
	Closed        bool              `json:"closed,omitempty"`
	URL           string            `json:"url,omitempty"`
	Fields        map[string]string `json:"fields,omitempty"`
	Data          map[string]any    `json:"data,omitempty"`
}

// OutcomeReport is written by an agent via `factory outcome` (or the local MCP tool) into FACTORY_OUT.
// Domain-specific payload fields (summary, questions, verdict, children, lessons, ...) live in Data
// and serialize flat at the top level of JSON for ergonomic CLI/MCP payloads.
type OutcomeReport struct {
	Node        string         `json:"node"`
	Outcome     string         `json:"outcome"`
	LaunchStage string         `json:"launch_stage,omitempty"`
	Note        string         `json:"note,omitempty"`
	Usage       *RunUsage      `json:"usage,omitempty"`
	Data        map[string]any `json:"data,omitempty"`
}

// MarshalJSON writes core envelope fields plus Data entries flat at top level.
func (r OutcomeReport) MarshalJSON() ([]byte, error) {
	m := make(map[string]any, len(r.Data)+5)
	for k, v := range r.Data {
		if v == nil || k == "node" || k == "outcome" || k == "launch_stage" || k == "note" || k == "usage" || k == "data" {
			continue
		}
		m[k] = v
	}
	m["node"] = r.Node
	m["outcome"] = r.Outcome
	if r.LaunchStage != "" {
		m["launch_stage"] = r.LaunchStage
	}
	if r.Note != "" {
		m["note"] = r.Note
	}
	if r.Usage != nil {
		m["usage"] = r.Usage
	}
	return json.Marshal(m)
}

// UnmarshalJSON reads core envelope fields and folds all extra top-level keys (plus nested "data") into Data.
func (r *OutcomeReport) UnmarshalJSON(b []byte) error {
	var fields struct {
		Usage *RunUsage `json:"usage"`
	}
	if err := json.Unmarshal(b, &fields); err != nil {
		return fmt.Errorf("decode outcome usage: %w", err)
	}
	if fields.Usage != nil && (fields.Usage.InputTokens < 0 || fields.Usage.OutputTokens < 0 || fields.Usage.CacheTokens < 0 || fields.Usage.CostUSD < 0) {
		return fmt.Errorf("outcome usage must be non-negative")
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		return fmt.Errorf("decode outcome fields: %w", err)
	}
	out := OutcomeReport{Usage: fields.Usage}
	if v, ok := raw["node"].(string); ok {
		out.Node = v
	}
	if v, ok := raw["outcome"].(string); ok {
		out.Outcome = v
	}
	if v, ok := raw["launch_stage"].(string); ok {
		out.LaunchStage = v
	}
	if v, ok := raw["note"].(string); ok {
		out.Note = v
	}
	data := map[string]any{}
	if nested, ok := raw["data"].(map[string]any); ok {
		maps.Copy(data, nested)
	}
	for k, v := range raw {
		switch k {
		case "node", "outcome", "launch_stage", "note", "usage", "data":
			continue
		default:
			if v != nil {
				data[k] = v
			}
		}
	}
	if len(data) > 0 {
		out.Data = data
	}
	*r = out
	return nil
}

// DataString returns string field k from r.Data, or "".
func (r OutcomeReport) DataString(k string) string {
	if r.Data == nil {
		return ""
	}
	s, _ := r.Data[k].(string)
	return s
}

// ToRunFacts maps a reported outcome to the run facts rules evaluate.
func (r OutcomeReport) ToRunFacts() *RunFacts {
	var data map[string]any
	if len(r.Data) > 0 {
		data = make(map[string]any, len(r.Data))
		maps.Copy(data, r.Data)
	}
	return &RunFacts{
		Node:    r.Node,
		Outcome: r.Outcome,
		Note:    r.Note,
		Data:    data,
	}
}

// RunFacts holds execution history and the latest run outcome for a task.
type RunFacts struct {
	ActiveRunID string         `json:"active_run_id,omitempty"`
	Node        string         `json:"node,omitempty"`
	Outcome     string         `json:"outcome,omitempty"`
	Note        string         `json:"note,omitempty"`
	FixRounds   int            `json:"fix_rounds,omitempty"`
	AgentRuns   int            `json:"agent_runs,omitempty"`
	CostUSD     float64        `json:"cost_usd,omitempty"`
	Data        map[string]any `json:"data,omitempty"`
}

// EnvFacts holds environment context evaluated by rules.
type EnvFacts struct {
	Name      string         `json:"name"`
	WriteRepo string         `json:"write_repo,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// FactMap is implemented by plugin fact structs that project into CEL and variable interpolation maps.
type FactMap interface {
	ToFactMap() map[string]any
}

// Facts is the complete, freshly-read state passed to Decide.
// Plugin fact providers attach domain values under Namespaces (e.g. "pr").
type Facts struct {
	Task       TaskFacts      `json:"task"`
	Run        *RunFacts      `json:"run,omitempty"`
	Env        EnvFacts       `json:"env"`
	Namespaces map[string]any `json:"namespaces,omitempty"`
	Extras     map[string]any `json:"extras,omitempty"`
}

// SetNamespace attaches a plugin fact value under namespace name.
func (f *Facts) SetNamespace(name string, val any) {
	if f.Namespaces == nil {
		f.Namespaces = map[string]any{}
	}
	f.Namespaces[name] = val
}

// Namespace returns the plugin fact value stored under name, if any.
func (f Facts) Namespace(name string) (any, bool) {
	if f.Namespaces == nil {
		return nil, false
	}
	v, ok := f.Namespaces[name]
	return v, ok
}

// Effect is a single idempotent state mutation decided by Decide.
type Effect struct {
	Key    string         `json:"key"`
	Kind   string         `json:"kind"`
	Target Ref            `json:"target"`
	Args   map[string]any `json:"args,omitempty"`
	Expect map[string]any `json:"expect,omitempty"`
	// DecidedStage is the stage the task was in when a stored stage.set was decided. A replay reads
	// fresh facts, so without it a move cannot be told from a no-op. Only stored decisions carry it;
	// it is nil, not empty, when unset because a task can be decided in the empty stage.
	DecidedStage *string `json:"decided_stage,omitempty"`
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

// DerivedEventSpec describes one follow-up domain event emitted when an effect succeeds.
type DerivedEventSpec struct {
	Kind     string
	DedupKey string // defaults to Kind when empty
	Data     map[string]any
}

// DerivedEvents maps applied effects to follow-up domain events in order, using core rules for
// stage.set and plugin-registered EffectSpecs for all domain effects.
func DerivedEvents(cw *CompiledWorkflow, envName string, task TaskRef, applied []Effect, at time.Time) []Event {
	var out []Event
	seen := map[string]int{}
	for _, eff := range applied {
		var specs []DerivedEventSpec
		if eff.Kind == EffectStageSet {
			data := map[string]any{}
			if v, ok := eff.Args["value"]; ok {
				data["stage"] = v
			}
			specs = []DerivedEventSpec{{Kind: EventStageChanged, Data: data}}
		} else if cw != nil {
			if es, ok := cw.EffectSpecs[eff.Kind]; ok && es.Derived != nil {
				specs = es.Derived(eff)
			}
		}
		for _, ds := range specs {
			if ds.Kind == "" {
				continue
			}
			dedupKey := ds.DedupKey
			if dedupKey == "" {
				dedupKey = ds.Kind
			}
			key := EffectKey("derived", ds.Kind, envName, task.Tracker, task.ID, eff.Key)
			if idx, dup := seen[dedupKey]; dup {
				out[idx].Key = key
				continue
			}
			seen[dedupKey] = len(out)
			out = append(out, Event{
				Key:         key,
				Kind:        ds.Kind,
				Environment: envName,
				Task:        task,
				Data:        ds.Data,
				At:          at,
			})
		}
	}
	return out
}

// PreconditionError indicates an optimistic Expect check failed (e.g., head moved or stage changed).
type PreconditionError struct {
	EffectKey string
	Field     string
	Want      any
	Got       any
}

func (e *PreconditionError) Error() string {
	return fmt.Sprintf("precondition failed for %s on %s: want %v, got %v", e.EffectKey, e.Field, e.Want, e.Got)
}
