package core_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Domain event kinds owned by this test "plugin"; core itself knows none of them.
const (
	evLabelAdded = "label.added"
	evTicketDone = "ticket.closed"
)

// Domain effect kinds registered below through the test Domain.
const (
	effLabelSet   = "label.set"
	effLabelUnset = "label.unset"
	effReviewPut  = "review.put"
	effCommentPut = "comment.put"
	effLogPut     = "log.put"
	effMerge      = "merge"
)

// prFacts is a tiny FactMap standing in for a VCS plugin's "pr" namespace.
type prFacts struct {
	Head, CI                      string
	Conflicting, Behind, Approved bool
}

func (p prFacts) ToFactMap() map[string]any {
	return map[string]any{
		"head": p.Head, "ci": p.CI,
		"conflicting": p.Conflicting, "behind": p.Behind, "approved_at_head": p.Approved,
	}
}

func taskLabels(t core.TaskFacts) []string {
	ls, _ := t.Data["labels"].([]string)
	if ls == nil {
		return []string{}
	}
	return ls
}

func hasLabel(t core.TaskFacts, l string) bool {
	for _, x := range taskLabels(t) {
		if x == l {
			return true
		}
	}
	return false
}

func withLabel(t core.TaskFacts, l string) core.TaskFacts {
	data := map[string]any{}
	for k, v := range t.Data {
		data[k] = v
	}
	data["labels"] = append(append([]string{}, taskLabels(t)...), l)
	t.Data = data
	return t
}

// runtimeStandIn claims the agent runtime sections of the sample definitions, which core cannot parse.
var runtimeStandIn = core.Domain{Name: "runtime", Sections: []string{"models", "defaults", "skills", "mcps", "tools", "roles", "agents", "executors"}}

// testRegistry registers a tiny domain through the pure core extension seams only.
func testRegistry() *core.Registry {
	reg := core.NewRegistry()
	reg.RegisterDomain(runtimeStandIn)

	labelKey := func(eff core.Effect, _ core.Facts, _ core.Event) string {
		return core.EffectKey(eff.Kind, eff.Target.Tracker, eff.Target.ID, eff.Args["value"].(string))
	}
	reg.RegisterDomain(core.Domain{
		Name:           "test",
		FactNamespaces: []string{"pr"},
		Events:         []core.EventSpec{{Kind: "label.added"}, {Kind: "ticket.closed"}, {Kind: "pr.merged"}},
		NodeKeys:       []string{"output", "results_branch_prefix"},
		Node: func(_ core.Definition, _ string, node core.NodeSpec) (core.NodePlan, error) {
			switch node.Config["output"] {
			case nil, "read-only", "create-pr", "push-to-source", "push-to-new-branch", "as-instructed":
				return core.NodePlan{}, nil
			}
			return core.NodePlan{}, fmt.Errorf("invalid output mode %v", node.Config["output"])
		},
		CELOptions: []cel.EnvOption{
			cel.Variable("labels", cel.ListType(cel.StringType)),
			cel.Function("upper",
				cel.Overload("upper_string", []*cel.Type{cel.StringType}, cel.StringType,
					cel.UnaryBinding(func(v ref.Val) ref.Val {
						return types.String(strings.ToUpper(string(v.(types.String))))
					}))),
		},
		CELVars: func(_ *core.CompiledWorkflow, f core.Facts) map[string]any {
			return map[string]any{"labels": taskLabels(f.Task)}
		},
		PreconditionAliases: map[string]string{"head": "pr.head"},
		Effects: []core.EffectSpec{
			{
				Kind: effLabelSet, DefaultTarget: "task", NaturalKey: labelKey,
				Derived: func(eff core.Effect) []core.DerivedEventSpec {
					v, _ := eff.Args["value"].(string)
					return []core.DerivedEventSpec{{Kind: evLabelAdded, DedupKey: evLabelAdded + ":" + v, Data: map[string]any{"label": v}}}
				},
			},
			{Kind: effLabelUnset, DefaultTarget: "task", NaturalKey: labelKey},
			{Kind: effReviewPut, DefaultTarget: "pr"},
			{Kind: effMerge, DefaultTarget: "pr", CommitLast: true},
			{Kind: effCommentPut, DefaultTarget: "task"},
			{Kind: effLogPut, Optional: true, AllowWhenHalted: true},
		},
		// Tracker "state_rules" analogue: Data["state"] maps to a stage through the tracker config block.
		Reconcile: func(wf *core.CompiledWorkflow, facts core.Facts, envName string, _ time.Time) ([]core.Effect, []core.RuleTrace, bool) {
			state, _ := facts.Task.Data["state"].(string)
			rules, _ := wf.Definition.Factory.Trackers[facts.Task.Tracker].Config["state_rules"].(map[string]any)
			action, _ := rules[state].(string)
			stage := map[string]string{"stop": "not-actionable", "blocked": "blocked"}[action]
			if stage == "" {
				return nil, nil, false
			}
			return []core.Effect{{
				Key:    core.EffectKey(core.EffectStageSet, facts.Task.Tracker, facts.Task.ID, stage),
				Kind:   core.EffectStageSet,
				Target: core.Ref{Kind: "task", Env: envName, Tracker: facts.Task.Tracker, ID: facts.Task.ID},
				Args:   map[string]any{"value": stage},
			}}, []core.RuleTrace{{RuleID: "state-rules:" + state, Matched: true}}, true
		},
	})
	return reg
}

// stubTracker records applied effects and always returns its fixed task.
type stubTracker struct {
	name    string
	task    core.TaskFacts
	applied []core.Effect
}

func (s *stubTracker) Name() string { return s.name }
func (s *stubTracker) ReadTask(context.Context, core.TaskRef) (core.TaskFacts, error) {
	return s.task, nil
}
func (s *stubTracker) ListActive(context.Context, map[string]string) ([]core.TaskRef, error) {
	return []core.TaskRef{{Tracker: s.name, ID: s.task.ID}}, nil
}
func (s *stubTracker) EnsureStages(context.Context, []string) error { return nil }
func (s *stubTracker) Apply(_ context.Context, eff core.Effect) error {
	s.applied = append(s.applied, eff)
	return nil
}
func (s *stubTracker) Poll(context.Context, map[string]string, time.Time) ([]core.Event, error) {
	return nil, nil
}

// statefulTracker applies label.set and stage.set to its task, like a real tracker would.
type statefulTracker struct{ stubTracker }

func (s *statefulTracker) Apply(_ context.Context, eff core.Effect) error {
	switch eff.Kind {
	case effLabelSet:
		s.task = withLabel(s.task, eff.Args["value"].(string))
	case core.EffectStageSet:
		s.task.Stage = eff.Args["value"].(string)
	}
	return nil
}

func compile(t *testing.T, def core.Definition) *core.CompiledWorkflow {
	t.Helper()
	cw, err := core.Compile(def, testRegistry())
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return cw
}
