package processkit

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	isoduration "github.com/sosodev/duration"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const (
	// EffectEventFired counts how often an event that may come again has come.
	EffectEventFired = "event.fired"

	// SinceProcess is the `since` of an event.fired whose count lasts as long as the task.
	SinceProcess = "process"

	varNow   = "now"
	varFired = "event_rounds"

	recordRound = "round"
)

// FiredKey is the process value that keeps the count of an event.
func FiredKey(event string) string { return "fired_" + StateKey(event) }

// dateLayouts are the forms of a date that people and trackers write. One without a zone is in UTC.
var dateLayouts = []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"}

// ParseDate reads an ISO 8601 date, with or without a time and a zone.
func ParseDate(text string) (time.Time, error) {
	text = strings.TrimSpace(text)
	for _, layout := range dateLayouts {
		if at, err := time.Parse(layout, text); err == nil {
			return at, nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a date such as 2026-12-01 or 2026-12-01T09:00:00Z", text)
}

// ParseMinutes reads an ISO 8601 duration of a minute or more.
func ParseMinutes(text string) (float64, error) {
	d, err := isoduration.Parse(strings.TrimSpace(text))
	if err != nil || d.ToTimeDuration() < time.Minute {
		return 0, fmt.Errorf("%q is not a duration of a minute or more, such as PT30M or P2D", text)
	}
	return d.ToTimeDuration().Minutes(), nil
}

// timeOptions adds now, reached(date), minutesOf(duration), fired(event), which is how often an event of
// this visit of the stage or of the whole process has come, and visitsIn(stage, stages), how often the
// task entered stage since it has been only in stages.
var timeOptions = []cel.EnvOption{
	cel.Variable(varNow, cel.TimestampType),
	cel.Variable(varFired, cel.MapType(cel.StringType, cel.IntType)),
	cel.Macros(
		cel.GlobalMacro("reached", 1, func(eh cel.MacroExprFactory, _ ast.Expr, args []ast.Expr) (ast.Expr, *common.Error) {
			return eh.NewCall(operators.LessEquals, eh.NewCall("dateOf", args[0]), eh.NewIdent(varNow)), nil
		}),
		cel.GlobalMacro("fired", 1, func(eh cel.MacroExprFactory, _ ast.Expr, args []ast.Expr) (ast.Expr, *common.Error) {
			rounds := eh.NewIdent(varFired)
			return eh.NewCall(operators.Conditional, eh.NewCall(operators.In, args[0], rounds),
				eh.NewCall(operators.Index, eh.NewIdent(varFired), eh.Copy(args[0])), eh.NewLiteral(types.Int(0))), nil
		}),
		cel.GlobalMacro("visitsIn", 2, func(eh cel.MacroExprFactory, _ ast.Expr, args []ast.Expr) (ast.Expr, *common.Error) {
			return eh.NewCall("visitsIn", eh.NewIdent(varVisits), args[0], args[1], eh.NewSelect(eh.NewIdent("task"), "stage_attempts")), nil
		}),
	),
	cel.Function("dateOf",
		cel.Overload("date_of_any", []*cel.Type{cel.DynType}, cel.TimestampType, cel.UnaryBinding(func(v ref.Val) ref.Val {
			if at, ok := v.(types.Timestamp); ok {
				return at
			}
			at, err := ParseDate(trackerkit.Str(v.Value()))
			if err != nil {
				return types.NewErr("%v", err)
			}
			return types.Timestamp{Time: at}
		}))),
	cel.Function("minutesOf",
		cel.Overload("minutes_of_any", []*cel.Type{cel.DynType}, cel.DoubleType, cel.UnaryBinding(func(v ref.Val) ref.Val {
			minutes, err := ParseMinutes(trackerkit.Str(v.Value()))
			if err != nil {
				return types.NewErr("%v", err)
			}
			return types.Double(minutes)
		}))),
	cel.Function("visitsIn",
		cel.Overload("visits_in_stages", []*cel.Type{cel.ListType(cel.DynType), cel.StringType, cel.ListType(cel.StringType), cel.DynType}, cel.IntType,
			cel.FunctionBinding(countVisits))),
}

// countVisits goes back through the history. A tracker without one still knows how often the task entered
// its present stage.
func countVisits(args ...ref.Val) ref.Val {
	visits, ok := args[0].Value().([]map[string]any)
	stages, isList := args[2].(traits.Lister)
	if !ok || !isList || len(visits) == 0 {
		return args[3]
	}
	n := 0
	for i := len(visits) - 1; i >= 0; i-- {
		stage := types.String(trackerkit.Str(visits[i]["stage"]))
		if stages.Contains(stage) != types.True {
			break
		}
		if stage == args[1] {
			n++
		}
	}
	return types.Int(n)
}

// rounds are the counts that belong to the present visit of the stage, and those of the whole process.
func rounds(task core.TaskFacts) map[string]int64 {
	out := map[string]int64{}
	values, err := trackerkit.StateValues(task)
	if err != nil {
		return out // the state facts report it
	}
	for key, v := range values {
		m, _ := v.(map[string]any)
		since, _ := m[recordStarted].(string)
		n, isCount := number(m[recordRound])
		if event, ok := strings.CutPrefix(key, FiredKey("")); ok && isCount && (since == SinceProcess || since == core.StageSinceText(task)) {
			out[event] = int64(n)
		}
	}
	return out
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func firedSpec(str func(string) core.ArgSpec) core.EffectSpec {
	return core.EffectSpec{
		Kind: EffectEventFired, DefaultTarget: "task", Description: "count an event that may come again",
		Args: map[string]core.ArgSpec{
			"event": str("event"), "since": str("when the task entered the stage, or `process`"),
			"round": str("how often it came before"), "every": str("minutes between two rounds of a timer"),
		},
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			return core.EffectKey(eff.Kind, eff.Target.Tracker, eff.Target.ID, text(eff, "event"), text(eff, "since"), text(eff, "round"))
		},
	}
}

// countEvent stores the count. Rounds of a timer that nobody saw, because the factory was down, count as
// one, so that a reminder does not come several times in a row.
func (h handler) countEvent(ctx context.Context, disp core.EffectDispatcher, eff core.Effect) error {
	var round, every float64
	_, _ = fmt.Sscan(text(eff, "round"), &round)
	_, _ = fmt.Sscan(text(eff, "every"), &every)
	round++
	since := text(eff, "since")
	if every > 0 {
		start, err := h.start(ctx, disp, eff, since)
		if err != nil {
			return err
		}
		if !start.IsZero() {
			round = max(round, float64(int(disp.Now().Sub(start).Minutes()/every)))
		}
	}
	return disp.DispatchEffect(ctx, core.Effect{Key: eff.Key + "|count", Kind: EffectStateSet, Target: eff.Target,
		Args: map[string]any{"key": FiredKey(text(eff, "event")), "value": map[string]any{recordStarted: since, recordRound: int(round)}}})
}

// start is when the time of a repeating timer began to run.
func (h handler) start(ctx context.Context, disp core.EffectDispatcher, eff core.Effect, since string) (time.Time, error) {
	if since != SinceProcess {
		at, err := time.Parse(time.RFC3339Nano, since)
		if err != nil {
			return time.Time{}, nil // the tracker does not know when the task entered the stage
		}
		return at, nil
	}
	tr, ok := disp.Tracker(eff.Target.Tracker)
	if !ok {
		return time.Time{}, fmt.Errorf("%s: no tracker %q", eff.Kind, eff.Target.Tracker)
	}
	tf, err := tr.ReadTask(ctx, core.TaskRef{Tracker: eff.Target.Tracker, ID: eff.Target.ID})
	if history := trackerkit.History(tf); err == nil && len(history) > 0 {
		return history[0].At, nil
	}
	return time.Time{}, err
}

func timeVars(facts core.Facts, into map[string]any) map[string]any {
	maps.Copy(into, map[string]any{varNow: time.Now().UTC(), varFired: rounds(facts.Task)})
	return into
}
