package trackerkit

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Tracker-owned event kinds.
const (
	EventLabelAdded          = "label.added"
	EventTicketClosed        = "ticket.closed"
	EventHumanComment        = "comment.by_person"
	EventFieldSetRequested   = "tracker.field_set"
	EventStageSetRequested   = "tracker.stage_set"
	EventLabelSetRequested   = "tracker.label_set"
	EventLabelUnsetRequested = "tracker.label_unset"
)

// Tracker-owned effect kinds.
const (
	EffectLabelSet      = "label.set"
	EffectLabelUnset    = "label.unset"
	EffectFieldSet      = "field.set"
	EffectCommentPut    = "comment.put"
	EffectCommentUpsert = "comment.upsert"
	EffectAssign        = "assign"
	EffectIssueCreate   = "issue.create"
	EffectLessonRecord  = "lesson.record"
	EffectBlockerPark   = "blocker.park"
)

// Config is the decoded tracker configuration block from factory.yaml's `trackers:` section.
type Config struct {
	Adapter      string            `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	URL          string            `yaml:"url,omitempty" json:"url,omitempty"`
	Project      string            `yaml:"project,omitempty" json:"project,omitempty"`
	Repo         string            `yaml:"repo,omitempty" json:"repo,omitempty"`
	Path         string            `yaml:"path,omitempty" json:"path,omitempty"`
	TokenEnv     string            `yaml:"token_env,omitempty" json:"token_env,omitempty"`
	LabelPrefix  string            `yaml:"label_prefix,omitempty" json:"label_prefix,omitempty"`
	DoneState    string            `yaml:"done_state,omitempty" json:"done_state,omitempty"`
	StateMirror  map[string]string `yaml:"state_mirror,omitempty" json:"state_mirror,omitempty"`
	StateRules   map[string]string `yaml:"state_rules,omitempty" json:"state_rules,omitempty"`
	ScopedPrefix []string          `yaml:"scoped_prefixes,omitempty" json:"scoped_prefixes,omitempty"`
	Extra        map[string]any    `yaml:"extra,omitempty" json:"extra,omitempty"`
}

// ParseConfig decodes a core.ProviderConfig into a typed trackerkit.Config and resolves
// relative Path values against pc.BaseDir.
func ParseConfig(pc core.ProviderConfig) (Config, error) {
	cfg := Config{Adapter: pc.Adapter}
	if err := pc.Decode(&cfg); err != nil {
		return Config{}, err
	}
	cfg.Adapter = pc.Adapter
	if cfg.Path != "" && pc.BaseDir != "" && !filepath.IsAbs(cfg.Path) {
		cfg.Path = filepath.Join(pc.BaseDir, cfg.Path)
	}
	return cfg, nil
}

// StageTransition records one historical stage change from a tracker.
type StageTransition struct {
	Stage string    `json:"stage"`
	At    time.Time `json:"at"`
	By    string    `json:"by,omitempty"`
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

// TaskInfo is the typed view of issue-tracker fields stored inside core.TaskFacts.Data.
type TaskInfo struct {
	Body                     string
	State                    string
	Labels                   []string
	Assignee                 string
	BlockersClosed           bool
	ChildrenClosed           bool
	Comments                 []Comment
	LastHumanCommentAfterBot bool
	History                  []StageTransition
}

// SetTaskData writes info into tf.Data so CEL rules and typed callers see the same tracker facts.
func SetTaskData(tf *core.TaskFacts, info TaskInfo) {
	if tf.Data == nil {
		tf.Data = map[string]any{}
	}
	labels := info.Labels
	if labels == nil {
		labels = []string{}
	}
	tf.Data["body"] = info.Body
	tf.Data["state"] = info.State
	tf.Data["labels"] = labels
	tf.Data["assignee"] = info.Assignee
	tf.Data["blockers_closed"] = info.BlockersClosed
	tf.Data["children_closed"] = info.ChildrenClosed
	tf.Data["comments"] = info.Comments
	tf.Data["last_human_comment_after_bot"] = info.LastHumanCommentAfterBot
	tf.Data["history"] = info.History
}

// ReadTaskData extracts a typed TaskInfo view from tf.Data (handling both Go structs and JSON-decoded maps).
func ReadTaskData(tf core.TaskFacts) TaskInfo {
	if tf.Data == nil {
		return TaskInfo{}
	}
	info := TaskInfo{
		Body:     strVal(tf.Data["body"]),
		State:    strVal(tf.Data["state"]),
		Labels:   Labels(tf),
		Assignee: strVal(tf.Data["assignee"]),
		Comments: Comments(tf),
		History:  History(tf),
	}
	info.BlockersClosed, _ = tf.Data["blockers_closed"].(bool)
	info.ChildrenClosed, _ = tf.Data["children_closed"].(bool)
	info.LastHumanCommentAfterBot, _ = tf.Data["last_human_comment_after_bot"].(bool)
	return info
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

// Labels returns the task's label slice from tf.Data["labels"].
func Labels(tf core.TaskFacts) []string {
	if tf.Data == nil {
		return nil
	}
	return StrList(tf.Data["labels"])
}

// HasLabel reports whether tf carries exact label l.
func HasLabel(tf core.TaskFacts, l string) bool {
	return Has(Labels(tf), l)
}

// State returns the native tracker state from tf.Data["state"].
func State(tf core.TaskFacts) string {
	if tf.Data == nil {
		return ""
	}
	return strVal(tf.Data["state"])
}

// Body returns the task description body from tf.Data["body"].
func Body(tf core.TaskFacts) string {
	if tf.Data == nil {
		return ""
	}
	return strVal(tf.Data["body"])
}

// Assignee returns the task assignee from tf.Data["assignee"].
func Assignee(tf core.TaskFacts) string {
	if tf.Data == nil {
		return ""
	}
	return strVal(tf.Data["assignee"])
}

// Comments extracts typed comments from tf.Data["comments"].
func Comments(tf core.TaskFacts) []Comment {
	if tf.Data == nil || tf.Data["comments"] == nil {
		return nil
	}
	switch v := tf.Data["comments"].(type) {
	case []Comment:
		return v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var out []Comment
		if err := json.Unmarshal(b, &out); err != nil {
			return nil
		}
		return out
	}
}

// History extracts typed stage transitions from tf.Data["history"].
func History(tf core.TaskFacts) []StageTransition {
	if tf.Data == nil || tf.Data["history"] == nil {
		return nil
	}
	switch v := tf.Data["history"].(type) {
	case []StageTransition:
		return v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var out []StageTransition
		if err := json.Unmarshal(b, &out); err != nil {
			return nil
		}
		return out
	}
}

// Plugin registers the issue-tracker domain kit: tracker EffectSpecs and EventSpecs, hasLabel/hasPrefix CEL
// macros, labels CEL var, label.added probe kind, comment.by_person wait-wake event, state_rules reconcile hook.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "trackerkit" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name:           "trackerkit",
		ProbeKinds:     []string{EventLabelAdded},
		Events:         events(),
		WaitWakeEvents: []string{EventHumanComment},
		Reconcile:      stateRulesReconcile,
		Validate:       validateTrackers,
		Filter:         matchTrackerFilter,
		CELVars:        labelsVar,
		CELOptions:     celOptions,
		Effects:        effectSpecs(),
		Rules:          requestRules(),
	})
	return nil
}

func requestRules() []core.RawRule {
	return []core.RawRule{
		{
			ID: "trackerkit:request.field_set",
			On: []string{EventFieldSetRequested},
			Do: []map[string]any{{EffectFieldSet: map[string]any{"field": "$event.field", "value": "$event.value"}}},
		},
		{
			ID: "trackerkit:request.stage_set",
			On: []string{EventStageSetRequested},
			Do: []map[string]any{{core.EffectStageSet: map[string]any{"value": "$event.value"}}},
		},
		{
			ID: "trackerkit:request.label_set",
			On: []string{EventLabelSetRequested},
			Do: []map[string]any{{EffectLabelSet: map[string]any{"value": "$event.value"}}},
		},
		{
			ID: "trackerkit:request.label_unset",
			On: []string{EventLabelUnsetRequested},
			Do: []map[string]any{{EffectLabelUnset: map[string]any{"value": "$event.value"}}},
		},
	}
}

// matchTrackerFilter handles the tracker node filter keys. A value in the event wins over task facts.
func matchTrackerFilter(key, want string, ev core.Event, facts core.Facts) (bool, bool) {
	raw, hasRaw := ev.Data[key]
	rawStr := ""
	if hasRaw && raw != nil {
		rawStr = fmt.Sprint(raw)
	}
	switch key {
	case "label", "tag":
		if hasRaw && (rawStr == want || Has(StrList(raw), want)) {
			return true, true
		}
		return HasLabel(facts.Task, want), true
	case "state":
		if hasRaw {
			return strings.EqualFold(rawStr, want), true
		}
		return strings.EqualFold(facts.Task.Stage, want) || strings.EqualFold(State(facts.Task), want), true
	case "assignee":
		if hasRaw {
			return strings.EqualFold(rawStr, want), true
		}
		return strings.EqualFold(Assignee(facts.Task), want), true
	case "tagsAll", "tagsAny", "tagsNone":
		return matchTagList(Labels(facts.Task), want, key), true
	}
	return false, false
}

// matchTagList compares labels case-insensitively with the comma-separated tags in csv.
func matchTagList(labels []string, csv, key string) bool {
	have := make(map[string]bool, len(labels))
	for _, l := range labels {
		have[strings.ToLower(strings.TrimSpace(l))] = true
	}
	for _, part := range strings.Split(csv, ",") {
		tag := strings.ToLower(strings.TrimSpace(part))
		if tag == "" {
			continue
		}
		switch {
		case key == "tagsAll" && !have[tag]:
			return false
		case key == "tagsAny" && have[tag]:
			return true
		case key == "tagsNone" && have[tag]:
			return false
		}
	}
	return key != "tagsAny"
}

func labelsVar(facts core.Facts) map[string]any {
	ls := Labels(facts.Task)
	if ls == nil {
		ls = []string{}
	}
	return map[string]any{"labels": ls}
}

var celOptions = []cel.EnvOption{
	cel.Variable("labels", cel.ListType(cel.StringType)),
	cel.Macros(
		cel.GlobalMacro("hasLabel", 1, func(eh cel.MacroExprFactory, _ ast.Expr, args []ast.Expr) (ast.Expr, *common.Error) {
			return eh.NewCall("hasLabel", eh.NewIdent("labels"), args[0]), nil
		}),
		cel.GlobalMacro("hasPrefix", 1, func(eh cel.MacroExprFactory, _ ast.Expr, args []ast.Expr) (ast.Expr, *common.Error) {
			return eh.NewCall("hasPrefix", eh.NewIdent("labels"), args[0]), nil
		}),
	),
	cel.Function("hasLabel",
		cel.Overload("hasLabel_list_string",
			[]*cel.Type{cel.ListType(cel.StringType), cel.StringType},
			cel.BoolType,
			cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
				target, ok := rhs.Value().(string)
				if !ok {
					return types.False
				}
				switch v := lhs.Value().(type) {
				case []string:
					for _, s := range v {
						if s == target {
							return types.True
						}
					}
				case []ref.Val:
					for _, item := range v {
						if s, ok := item.Value().(string); ok && s == target {
							return types.True
						}
					}
				}
				return types.False
			}),
		),
	),
	cel.Function("hasPrefix",
		cel.Overload("hasPrefix_list_string",
			[]*cel.Type{cel.ListType(cel.StringType), cel.StringType},
			cel.BoolType,
			cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
				prefix, ok := rhs.Value().(string)
				if !ok {
					return types.False
				}
				switch v := lhs.Value().(type) {
				case []string:
					for _, s := range v {
						if strings.HasPrefix(s, prefix) {
							return types.True
						}
					}
				case []ref.Val:
					for _, item := range v {
						if s, ok := item.Value().(string); ok && strings.HasPrefix(s, prefix) {
							return types.True
						}
					}
				}
				return types.False
			}),
		),
	),
}

func effectSpecs() []core.EffectSpec {
	labelKey := func(eff core.Effect, _ core.Facts, _ core.Event) string {
		return core.EffectKey(eff.Kind, eff.Target.Kind, eff.Target.Tracker, eff.Target.Attr("repo"), eff.Target.ID, ArgValue(eff))
	}

	specs := []core.EffectSpec{{
		Kind:          EffectLabelSet,
		DefaultTarget: "task",
		NaturalKey:    labelKey,
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			val := fmt.Sprint(eff.Args["value"])
			return []core.DerivedEventSpec{{
				Kind:     EventLabelAdded,
				DedupKey: EventLabelAdded + ":" + val,
				Data:     map[string]any{"label": eff.Args["value"]},
			}}
		},
	}, {
		Kind:          EffectLabelUnset,
		DefaultTarget: "task",
		NaturalKey:    labelKey,
	}, {
		Kind:          EffectCommentUpsert,
		DefaultTarget: "task",
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			slot := fmt.Sprintf("%v", eff.Args["slot"])
			return core.EffectKey(eff.Kind, eff.Target.Kind, eff.Target.Tracker, eff.Target.ID, slot)
		},
	}}
	for _, k := range []string{EffectFieldSet, EffectCommentPut, EffectAssign, EffectIssueCreate, EffectLessonRecord, EffectBlockerPark} {
		specs = append(specs, core.EffectSpec{Kind: k, DefaultTarget: "task"})
	}
	return specs
}

func validateTrackers(cw *core.CompiledWorkflow, _ *core.Registry, _ string) []error {
	var errs []error
	for name, tc := range cw.Definition.Factory.Trackers {
		if _, err := ParseConfig(tc); err != nil {
			errs = append(errs, fmt.Errorf("tracker %q: invalid config: %w", name, err))
		}
	}
	return errs
}

func lookupStateRule(pc core.ProviderConfig, state string) (string, bool) {
	if len(pc.Config) == 0 {
		return "", false
	}
	switch m := pc.Config["state_rules"].(type) {
	case map[string]string:
		v, ok := m[state]
		return v, ok
	case map[string]any:
		raw, ok := m[state]
		if !ok {
			return "", false
		}
		s, ok := raw.(string)
		return s, ok
	}
	return "", false
}

// stateRulesReconcile honors tracker state_rules (e.g. YouTrack "Won't fix" -> stop, "To be discussed" -> blocked).
func stateRulesReconcile(wf *core.CompiledWorkflow, facts core.Facts, envName string, _ time.Time) ([]core.Effect, []core.RuleTrace, bool) {
	state := State(facts.Task)
	if state == "" {
		return nil, nil, false
	}
	pc, ok := wf.Definition.Factory.Trackers[facts.Task.Tracker]
	if !ok {
		return nil, nil, false
	}
	action, matched := lookupStateRule(pc, state)
	if !matched {
		return nil, nil, false
	}
	switch action {
	case "stop":
		if !wf.IsFinalStage(facts.Task.Stage) {
			return []core.Effect{{
				Key:    core.EffectKey(core.EffectStageSet, facts.Task.Tracker, facts.Task.ID, "not-actionable"),
				Kind:   core.EffectStageSet,
				Target: core.Ref{Kind: "task", Env: envName, Tracker: facts.Task.Tracker, ID: facts.Task.ID},
				Args:   map[string]any{"value": "not-actionable", "reason": "tracker state rule: " + state},
			}}, []core.RuleTrace{{RuleID: "state_rule:stop", Matched: true}}, true
		}
		return nil, nil, true
	case "blocked":
		if facts.Task.Stage != "blocked" && !wf.IsFinalStage(facts.Task.Stage) {
			return []core.Effect{{
				Key:    core.EffectKey(core.EffectStageSet, facts.Task.Tracker, facts.Task.ID, "blocked"),
				Kind:   core.EffectStageSet,
				Target: core.Ref{Kind: "task", Env: envName, Tracker: facts.Task.Tracker, ID: facts.Task.ID},
				Args:   map[string]any{"value": "blocked", "reason": "tracker state rule: " + state},
			}}, []core.RuleTrace{{RuleID: "state_rule:blocked", Matched: true}}, true
		}
		return nil, nil, true
	}
	return nil, nil, false
}
