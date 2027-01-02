// Package processkit has what a process needs beyond one task in one stage: subtasks, messages between
// tasks, signals to many, and a log of the steps that a person can read on the task. Every way to
// describe a process uses the same effects: YAML by hand, BPMN and agent-driven processes by themselves.
package processkit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const (
	EffectSubtaskStart  = "subtask.start"
	EffectSubtaskCancel = "subtask.cancel"
	EffectSubtaskReport = "subtask.report"
	EffectMessageSend   = "message.send"
	EffectSignalSend    = "signal.send"
	EffectProcessLog    = "process.log"

	// EffectStateSet is the effect of the state plugin.
	EffectStateSet = "state.set"
	// EffectDecisionMake is the effect of the dmn plugin.
	EffectDecisionMake = "decision.make"

	// StageCancelled is where a subtask ends when its parent no longer waits for it.
	StageCancelled = "cancelled"
	// maxSubtasks is how many subtasks one step may open when the effect has no `max`.
	maxSubtasks = 20

	name = "process"
)

// Plugin registers the effects, the `subtasks` facts and the CEL function holds.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return name }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name: name, Effects: effectSpecs(), FactNamespaces: []string{FactSubtasks}, CELOptions: slices.Concat(celOptions, timeOptions), CELVars: celVars,
		Validate: validateSubtasks,
		Extension: func(cw *core.CompiledWorkflow, _ *core.Registry) (core.Extension, error) {
			return core.Extension{Facts: subtaskFacts{cw: cw}, Effects: handler{cw: cw}}, nil
		},
	})
	return nil
}

// StateKey is the process value that keeps the record of a step or the payload of a message: a name
// that CEL can read as state.<key>.
func StateKey(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, name)
}

// MessageLabel and SignalLabel mark a task that got a message or a signal. A person may add one by hand.
func MessageLabel(name string) string { return "message:" + name }
func SignalLabel(name string) string  { return "signal:" + name }

// celOptions adds holds(cond), which is false where cond fails, for example on a value nobody set, and
// minutesIn(stages), the minutes since the task entered the first of these stages without leaving them.
var celOptions = []cel.EnvOption{
	cel.Variable(varVisits, cel.ListType(cel.DynType)),
	cel.Function("holds", cel.Overload("holds_any", []*cel.Type{cel.DynType}, cel.BoolType,
		cel.OverloadIsNonStrict(), cel.UnaryBinding(func(v ref.Val) ref.Val { return types.Bool(v == types.True) }))),
	cel.Macros(cel.GlobalMacro("minutesIn", 1, func(eh cel.MacroExprFactory, _ ast.Expr, args []ast.Expr) (ast.Expr, *common.Error) {
		return eh.NewCall("minutesIn", eh.NewIdent(varVisits), args[0]), nil
	})),
	cel.Function("minutesIn", cel.Overload("minutes_in_visits_stages", []*cel.Type{cel.ListType(cel.DynType), cel.ListType(cel.StringType)}, cel.DoubleType,
		cel.BinaryBinding(func(visits, stages ref.Val) ref.Val {
			vs, ok := visits.Value().([]map[string]any)
			list, isList := stages.(traits.Lister)
			if !ok || !isList {
				return types.Double(0)
			}
			minutes := 0.0
			for _, v := range slices.Backward(vs) {
				if list.Contains(types.String(trackerkit.Str(v["stage"]))) != types.True {
					break
				}
				minutes, _ = v["minutes"].(float64)
			}
			return types.Double(minutes)
		}))),
}

// varVisits lists the stages of the history of a task and how long ago the task entered each.
const varVisits = "stage_visits"

// celVars leaves the visits empty while the tracker has not listed the last move yet.
func celVars(_ *core.CompiledWorkflow, facts core.Facts) map[string]any {
	out := []map[string]any{}
	history := trackerkit.History(facts.Task)
	if n := len(history); n > 0 && history[n-1].Stage == facts.Task.Stage {
		for _, h := range history {
			out = append(out, map[string]any{"stage": h.Stage, "minutes": time.Since(h.At).Minutes()})
		}
	}
	return timeVars(facts, map[string]any{varVisits: out})
}

func effectSpecs() []core.EffectSpec {
	str := func(text string) core.ArgSpec { return core.ArgSpec{Type: core.ArgString, Description: text} }
	return []core.EffectSpec{{
		Kind: EffectSubtaskStart, DefaultTarget: "task", Description: "open a subtask, or the subtasks of a step that waits for them",
		Args: map[string]core.ArgSpec{
			"stage": str("stage the subtasks start in"), "step": str("step that waits for them, none by default"),
			"title": str("title; $item is the item of this subtask"), "body": str("text"),
			"each":        {Type: core.ArgJSON, Description: "list: one subtask for each item, which finds it in state.item"},
			"max":         {Type: core.ArgInt, Description: "how many items are allowed, 20 by default"},
			"environment": str("environment of the subtasks, the one of the task by default"),
			"labels":      {Type: core.ArgStringList, Description: "labels"}, "fields": {Type: core.ArgJSON, Description: "fields"},
		},
		NaturalKey: func(eff core.Effect, _ core.Facts, ev core.Event) string {
			if text(eff, "step") == "" {
				return core.EffectKey(eff.Kind, eff.Target.Tracker, eff.Target.ID, text(eff, "stage"), ev.Key)
			}
			return core.EffectKey(eff.Kind, eff.Target.Tracker, eff.Target.ID, text(eff, "step"), visit(eff), fmt.Sprint(len(trackerkit.StrList(eff.Args["tasks"]))))
		},
	}, {
		Kind: EffectSubtaskCancel, DefaultTarget: "task", Description: "end the open subtasks of a step",
		Args: map[string]core.ArgSpec{"step": str("step that opened them")},
	}, {
		Kind: EffectSubtaskReport, DefaultTarget: "task", Description: "comment on the task that this one is a part of; does nothing without one",
		Args: map[string]core.ArgSpec{"value": str("comment text")},
	}, {
		Kind: EffectMessageSend, DefaultTarget: "env", Description: "hand a message to the task that waits for it",
		Args: map[string]core.ArgSpec{
			"name": str("name of the message"), "task": str("ID of the task"), "key": str("or the key its task.create had"),
			"payload": {Type: core.ArgJSON, Description: "data, kept as state.<name>"},
		},
	}, {
		Kind: EffectSignalSend, DefaultTarget: "env", Description: "wake every task that waits for a signal",
		Args: map[string]core.ArgSpec{"name": str("name of the signal"), "stages": {Type: core.ArgStringList, Description: "stages that wait for it"}},
	}, {
		Kind: EffectProcessLog, DefaultTarget: "task", Description: "write how a step ended as a comment",
		Args: map[string]core.ArgSpec{"step": str("step"), "result": str("how it ended"), "text": str("details")},
	}, firedSpec(str)}
}

// visit identifies what the subtasks belong to: one visit of the stage, and one round of an event that comes
// more than once in it.
func visit(eff core.Effect) string {
	if round := text(eff, recordRound); round != "" {
		return text(eff, "since") + "#" + round
	}
	return text(eff, "since")
}

func text(eff core.Effect, arg string) string {
	return strings.TrimSpace(trackerkit.Str(eff.Args[arg]))
}

type handler struct{ cw *core.CompiledWorkflow }

func (handler) Name() string { return name }
func (handler) Kinds() []string {
	return []string{EffectSubtaskStart, EffectSubtaskCancel, EffectSubtaskReport, EffectMessageSend, EffectSignalSend, EffectProcessLog, EffectEventFired}
}

func (h handler) Apply(ctx context.Context, eff core.Effect) error {
	disp := core.EffectDispatcherFrom(ctx)
	if disp == nil {
		return fmt.Errorf("%s needs an engine", eff.Kind)
	}
	switch eff.Kind {
	case EffectSubtaskStart:
		return h.startSubtasks(ctx, disp, eff)
	case EffectSubtaskCancel:
		return h.cancelSubtasks(ctx, disp, core.TaskRef{Tracker: eff.Target.Tracker, ID: eff.Target.ID}, text(eff, "step"))
	case EffectSubtaskReport:
		return h.reportToParent(ctx, disp, eff)
	case EffectMessageSend:
		return h.sendMessage(ctx, disp, eff)
	case EffectSignalSend:
		return h.sendSignal(ctx, disp, eff)
	case EffectEventFired:
		return h.countEvent(ctx, disp, eff)
	}
	return disp.DispatchEffect(ctx, core.Effect{Key: eff.Key + "|comment", Kind: trackerkit.EffectCommentPut, Target: eff.Target,
		Args: map[string]any{"body": trackerkit.NoMarkers(logText(text(eff, "step"), text(eff, "result"), text(eff, "text")))}})
}

// logText tells how a step ended. What the agent of the step wrote stands as it is.
func logText(step, result, details string) string {
	said := ""
	switch result {
	case "done":
		said = fmt.Sprintf("“%s” is done.", step)
	case "failed":
		said = fmt.Sprintf("“%s” failed.", step)
	case "stopped":
		said = fmt.Sprintf("“%s” was stopped.", step)
	default:
		said = fmt.Sprintf("“%s” ended with “%s”.", step, result)
	}
	switch {
	case details == "":
		return said
	case result == "failed" || result == "stopped":
		return said + "\n\n" + details
	}
	return details
}

func taskTarget(ref core.TaskRef) core.Ref {
	return core.Ref{Kind: "task", Tracker: ref.Tracker, ID: ref.ID}
}

// tracker returns the tracker of env. Effects on another task go to it directly: the engine would
// count them as moves of the task of this event.
func (h handler) tracker(disp core.EffectDispatcher, env string) (string, core.Tracker, error) {
	trackerName := trackerkit.EnvTracker(h.cw.Definition, env)
	tr, ok := disp.Tracker(trackerName)
	if !ok {
		return "", nil, fmt.Errorf("environment %q has no tracker", env)
	}
	return trackerName, tr, nil
}

func (h handler) sendMessage(ctx context.Context, disp core.EffectDispatcher, eff core.Effect) error {
	message, id, key := text(eff, "name"), text(eff, "task"), text(eff, "key")
	trackerName, tr, err := h.tracker(disp, eff.Target.Env)
	if err != nil {
		return fmt.Errorf("message.send: %w", err)
	}
	ref := trackerkit.ParseRef(id, trackerName)
	if id == "" {
		finder, ok := tr.(core.TaskFinder)
		if !ok || key == "" {
			return fmt.Errorf("message.send %s needs the task, or a key on a tracker that finds tasks by key", message)
		}
		found := false
		if ref, found, err = finder.FindTask(ctx, core.EffectKey(trackerkit.EffectTaskCreate, eff.Target.Env, key)); err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("message.send %s: environment %q has no task with the key %q", message, eff.Target.Env, key)
		}
	}
	if tf, err := tr.ReadTask(ctx, ref); err != nil || tf.Closed {
		return err
	}
	if payload, ok := eff.Args["payload"]; ok && payload != nil {
		note, err := trackerkit.StateComment(taskTarget(ref), StateKey(message), payload)
		if err != nil {
			return err
		}
		if err := tr.Apply(ctx, note); err != nil {
			return err
		}
	}
	return setLabel(ctx, tr, ref, MessageLabel(message))
}

func (h handler) sendSignal(ctx context.Context, disp core.EffectDispatcher, eff core.Effect) error {
	trackerName, tr, err := h.tracker(disp, eff.Target.Env)
	if err != nil {
		return fmt.Errorf("signal.send: %w", err)
	}
	refs, err := tr.ListActive(ctx, h.cw.Definition.Factory.Environments[eff.Target.Env].Scope)
	if err != nil {
		return err
	}
	stages := trackerkit.StrList(eff.Args["stages"])
	var errs []error
	for _, ref := range refs {
		tf, err := tr.ReadTask(ctx, ref)
		if err == nil && trackerkit.Has(stages, tf.Stage) {
			err = setLabel(ctx, tr, core.TaskRef{Tracker: trackerName, ID: ref.ID}, SignalLabel(text(eff, "name")))
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func setLabel(ctx context.Context, tr core.Tracker, ref core.TaskRef, label string) error {
	return tr.Apply(ctx, core.Effect{Kind: trackerkit.EffectLabelSet, Target: taskTarget(ref), Args: map[string]any{"value": label}})
}
