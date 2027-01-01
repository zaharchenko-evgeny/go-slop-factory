package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printPlan(w io.Writer, plan core.Plan) {
	fmt.Fprintf(w, "plan (%s):\n", plan.Surface)
	for _, it := range plan.Items {
		fmt.Fprintf(w, "  %-6s %-14s %s %s\n", it.Action, it.Kind, it.Name, it.Detail)
	}
}

func printTickResult(w io.Writer, res *core.TickResult) {
	mode := "applied"
	if res.DryRun {
		mode = "dry-run"
	}
	subject := fmt.Sprintf("task=%s env=%s stage=%s", res.Event.Task, res.Event.Environment, res.Facts.Task.Stage)
	if res.Event.Task.ID == "" && res.Event.Kind == core.EventRunAction {
		subject = fmt.Sprintf("node=%v action=%v env=%s", res.Event.Data["node"], res.Event.Data["action"], res.Event.Environment)
	} else if res.Event.Task.ID == "" && res.Event.Kind == core.EventRunFinished {
		subject = fmt.Sprintf("node=%v outcome=%v env=%s", res.Event.Data["node"], res.Event.Data["outcome"], res.Event.Environment)
	}
	fmt.Fprintf(w, "%s (%s: %d/%d effects)\n", subject, mode, res.Applied, len(res.Effects))
	for _, tr := range res.Traces {
		if tr.Matched {
			fmt.Fprintf(w, "  matched rule: %s\n", tr.RuleID)
		}
	}
	for _, ef := range res.Effects {
		fmt.Fprintf(w, "  effect: %s key=%s target=%s:%s args=%v\n", ef.Kind, ef.Key, ef.Target.Kind, ef.Target.ID, ef.Args)
	}
}
