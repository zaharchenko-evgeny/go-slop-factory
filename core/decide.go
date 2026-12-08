package core

import (
	"fmt"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
)

// RuleTrace records why a rule matched or did not match (used by --dry-run and troubleshooting).
type RuleTrace struct {
	RuleID  string `json:"rule_id"`
	Matched bool   `json:"matched"`
	Reason  string `json:"reason,omitempty"`
}

// Decide is the pure core decision function: zero I/O, fail-closed CEL, natural keys, stage.set ordered last.
func Decide(wf *CompiledWorkflow, facts Facts, ev Event) ([]Effect, []RuleTrace) {
	if wf == nil {
		return nil, nil
	}
	now := ev.At
	if now.IsZero() {
		now = time.Now()
	}
	vars := buildCELVars(facts, ev, now)

	var effects []Effect
	var traces []RuleTrace
	seenKeys := map[string]bool{}

	for _, rule := range wf.Rules {
		if len(rule.On) > 0 && !rule.On[ev.Kind] {
			continue
		}
		if len(rule.Environments) > 0 && ev.Environment != "" && !rule.Environments[ev.Environment] {
			continue
		}
		matched, reason := evalCELFailClosed(rule.WhenProg, vars)
		traces = append(traces, RuleTrace{RuleID: rule.ID, Matched: matched, Reason: reason})
		if !matched {
			continue
		}
		for _, cef := range rule.Do {
			eff := instantiateEffect(cef, facts, ev)
			if eff.Kind == EffectRunStart {
				if kind, reason, exceeded := checkRunLimits(wf, facts, eff); exceeded {
					traces = append(traces, RuleTrace{RuleID: "limit:" + kind, Matched: true, Reason: reason})
					for _, limitEff := range limitBlockedEffects(wf, facts, kind, reason) {
						if !seenKeys[limitEff.Key] {
							seenKeys[limitEff.Key] = true
							effects = append(effects, limitEff)
						}
					}
					continue
				}
			}
			if seenKeys[eff.Key] {
				continue
			}
			seenKeys[eff.Key] = true
			effects = append(effects, eff)
		}
	}

	return orderEffects(effects), traces
}

// ReconcileDecide derives recovery effects from current Facts without relying on prior events (R7, R8).
func ReconcileDecide(wf *CompiledWorkflow, facts Facts, envName string, now time.Time) ([]Effect, []RuleTrace) {
	if wf == nil {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	ev := Event{
		Key:         EffectKey("reconcile", envName, facts.Task.Tracker, facts.Task.ID, facts.Task.Stage),
		Kind:        EventScheduleTick,
		Environment: envName,
		Task:        TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID},
		At:          now,
	}

	// 1. Honor tracker human state_rules (e.g. YouTrack "Won't fix" -> stop, "To be discussed" -> blocked).
	if tc, ok := wf.Definition.Factory.Trackers[facts.Task.Tracker]; ok && facts.Task.State != "" {
		if action, matched := tc.StateRules[facts.Task.State]; matched {
			switch action {
			case "stop":
				if !wf.isFinal(facts.Task.Stage) {
					return []Effect{{
						Key:    EffectKey(EffectStageSet, facts.Task.Tracker, facts.Task.ID, "not-actionable"),
						Kind:   EffectStageSet,
						Target: Ref{Kind: "task", Tracker: facts.Task.Tracker, ID: facts.Task.ID},
						Args:   map[string]any{"value": "not-actionable", "reason": "tracker state rule: " + facts.Task.State},
					}}, []RuleTrace{{RuleID: "state_rule:stop", Matched: true}}
				}
				return nil, nil
			case "blocked":
				if facts.Task.Stage != "blocked" && !wf.isFinal(facts.Task.Stage) {
					return []Effect{{
						Key:    EffectKey(EffectStageSet, facts.Task.Tracker, facts.Task.ID, "blocked"),
						Kind:   EffectStageSet,
						Target: Ref{Kind: "task", Tracker: facts.Task.Tracker, ID: facts.Task.ID},
						Args:   map[string]any{"value": "blocked", "reason": "tracker state rule: " + facts.Task.State},
					}}, []RuleTrace{{RuleID: "state_rule:blocked", Matched: true}}
				}
				return nil, nil
			}
		}
	}

	stage, hasStage := wf.Stages[facts.Task.Stage]
	if !hasStage || stage.Kind == "final" {
		return nil, nil
	}

	vars := buildCELVars(facts, ev, now)

	// 2. Working stage: check completion evidence first, then timeout -> run.lost.
	if stage.Kind == "working" {
		if stage.EvidenceProg != nil {
			if ok, _ := evalCELFailClosed(stage.EvidenceProg, vars); ok && stage.NextOnEvidence != "" {
				return []Effect{{
					Key:    EffectKey(EffectStageSet, facts.Task.Tracker, facts.Task.ID, stage.NextOnEvidence),
					Kind:   EffectStageSet,
					Target: Ref{Kind: "task", Tracker: facts.Task.Tracker, ID: facts.Task.ID},
					Args:   map[string]any{"value": stage.NextOnEvidence},
				}}, []RuleTrace{{RuleID: "reconcile:evidence:" + stage.Name, Matched: true}}
			}
		}
		if !facts.Task.StageSince.IsZero() && now.Sub(facts.Task.StageSince) >= stage.Timeout {
			// Emit run.lost first; if no rule handles run.lost, re-fire stage.changed for the working stage.
			lostEv := Event{
				Key:         EffectKey("run.lost", envName, facts.Task.Tracker, facts.Task.ID, stage.Name, fmt.Sprintf("%d", facts.Task.StageAttempts)),
				Kind:        EventRunLost,
				Environment: envName,
				Task:        ev.Task,
				Data:        map[string]any{"stage": stage.Name, "node": stage.OwnerNode},
				At:          now,
			}
			effs, traces := Decide(wf, facts, lostEv)
			if len(effs) > 0 {
				return effs, traces
			}
			retryEv := Event{
				Key:         EffectKey("reconcile.retry", envName, facts.Task.Tracker, facts.Task.ID, stage.Name, fmt.Sprintf("%d", facts.Task.StageAttempts)),
				Kind:        EventStageChanged,
				Environment: envName,
				Task:        ev.Task,
				Data:        map[string]any{"stage": stage.Name, "retry": true},
				At:          now,
			}
			return Decide(wf, facts, retryEv)
		}
	}

	// 3. Waiting stage: evaluate exit condition, and if met, run Decide with human comment / stage tick.
	if stage.Kind == "waiting" && stage.WaitProg != nil {
		if ok, _ := evalCELFailClosed(stage.WaitProg, vars); ok {
			wakeEv := Event{
				Key:         EffectKey("reconcile.wake", envName, facts.Task.Tracker, facts.Task.ID, stage.Name),
				Kind:        EventHumanComment,
				Environment: envName,
				Task:        ev.Task,
				Data:        map[string]any{"stage": stage.Name},
				At:          now,
			}
			effs, traces := Decide(wf, facts, wakeEv)
			if len(effs) > 0 {
				return effs, traces
			}
		}
	}

	// 4. General schedule tick rules (e.g., merge ready after CI finishes).
	return Decide(wf, facts, ev)
}

func (wf *CompiledWorkflow) isFinal(stage string) bool {
	s, ok := wf.Stages[stage]
	return ok && s.Kind == "final"
}

func evalCELFailClosed(prg cel.Program, vars map[string]any) (bool, string) {
	if prg == nil {
		return true, ""
	}
	val, _, err := prg.Eval(vars)
	if err != nil {
		return false, "cel error (fail-closed): " + err.Error()
	}
	b, ok := val.Value().(bool)
	if !ok {
		return false, "cel non-bool result (fail-closed)"
	}
	return b, ""
}

func buildCELVars(facts Facts, ev Event, now time.Time) map[string]any {
	labels := facts.Task.Labels
	if labels == nil {
		labels = []string{}
	}
	fields := facts.Task.Fields
	if fields == nil {
		fields = map[string]string{}
	}
	taskMap := map[string]any{
		"id":                           facts.Task.ID,
		"tracker":                      facts.Task.Tracker,
		"title":                        facts.Task.Title,
		"stage":                        facts.Task.Stage,
		"state":                        facts.Task.State,
		"labels":                       labels,
		"fields":                       fields,
		"assignee":                     facts.Task.Assignee,
		"blockers_closed":              facts.Task.BlockersClosed,
		"children_closed":              facts.Task.ChildrenClosed,
		"last_human_comment_after_bot": facts.Task.LastHumanCommentAfterBot,
		"stage_attempts":               int64(facts.Task.StageAttempts),
		"closed":                       facts.Task.Closed,
	}

	var prVal any
	if facts.PR != nil {
		prVal = map[string]any{
			"number":                       int64(facts.PR.Number),
			"repo":                         facts.PR.Repo,
			"branch":                       facts.PR.Branch,
			"head":                         facts.PR.Head,
			"base":                         facts.PR.Base,
			"author":                       facts.PR.Author,
			"ci":                           facts.PR.CI,
			"approved_at_head":             facts.PR.ApprovedAtHead,
			"changes_requested_at_head":    facts.PR.ChangesRequestedAtHead,
			"product_changed":              facts.PR.ProductChanged,
			"conflicting":                  facts.PR.Conflicting,
			"behind":                       facts.PR.Behind,
			"merged":                       facts.PR.Merged,
			"external_review_wait_expired": facts.PR.ExternalReviewWaitExpired,
		}
	}

	var runVal any
	if facts.Run != nil {
		runVal = map[string]any{
			"active_run_id": facts.Run.ActiveRunID,
			"node":          facts.Run.Node,
			"outcome":       facts.Run.Outcome,
			"fix_rounds":    int64(facts.Run.FixRounds),
			"agent_runs":    int64(facts.Run.AgentRuns),
			"cost_usd":      facts.Run.CostUSD,
			"size_estimate": int64(facts.Run.SizeEstimate),
		}
	} else {
		runVal = map[string]any{
			"active_run_id": "",
			"node":          "",
			"outcome":       "",
			"fix_rounds":    int64(0),
			"agent_runs":    int64(0),
			"cost_usd":      float64(0),
			"size_estimate": int64(0),
		}
	}

	envMap := map[string]any{
		"name":       facts.Env.Name,
		"write_repo": facts.Env.WriteRepo,
		"ci_mode":    facts.Env.CIMode,
		"main_red":   facts.Env.MainRed,
	}

	eventMap := map[string]any{
		"key":          ev.Key,
		"kind":         ev.Kind,
		"environment":  ev.Environment,
		"node":         "",
		"outcome":      "",
		"launch_stage": "",
	}
	for k, v := range ev.Data {
		eventMap[k] = v
	}

	extras := facts.Extras
	if extras == nil {
		extras = map[string]any{}
	}

	var ageMin float64
	if !facts.Task.StageSince.IsZero() {
		ageMin = now.Sub(facts.Task.StageSince).Minutes()
	}

	return map[string]any{
		"task":              taskMap,
		"pr":                prVal,
		"run":               runVal,
		"env":               envMap,
		"event":             eventMap,
		"extras":            extras,
		"labels":            labels,
		"stage_age_minutes": ageMin,
	}
}

func instantiateEffect(cef CompiledEffect, facts Facts, ev Event) Effect {
	args := resolveMap(cef.Args, facts, ev)
	expect := resolveMap(cef.Expect, facts, ev)

	target := resolveTarget(cef, facts, ev)
	key := naturalKey(cef.Kind, target, args, expect, facts, ev)

	return Effect{
		Key:    key,
		Kind:   cef.Kind,
		Target: target,
		Args:   args,
		Expect: expect,
	}
}

func resolveTarget(cef CompiledEffect, facts Facts, ev Event) Ref {
	tKind := cef.Target
	if tKind == "" {
		switch cef.Kind {
		case EffectPROpen, EffectReviewPut, EffectPRRequestReviewers, EffectPRMirrorStage, EffectBranchUpdate, EffectMerge:
			tKind = "pr"
		case EffectRunStart, EffectRunCancel:
			tKind = "env"
		default:
			tKind = "task"
		}
	}
	ref := Ref{
		Kind:    tKind,
		Tracker: facts.Task.Tracker,
		ID:      facts.Task.ID,
		Repo:    facts.Env.WriteRepo,
	}
	if facts.PR != nil {
		if facts.PR.Repo != "" {
			ref.Repo = facts.PR.Repo
		}
		ref.Branch = facts.PR.Branch
	}
	if tKind == "env" && ev.Environment != "" {
		ref.ID = ev.Environment
	}
	return ref
}

func naturalKey(kind string, target Ref, args, expect map[string]any, facts Facts, ev Event) string {
	valStr := fmt.Sprintf("%v", args["value"])
	if args["value"] == nil {
		valStr = ""
	}
	switch kind {
	case EffectStageSet:
		return EffectKey(kind, target.Tracker, target.ID, valStr)
	case EffectLabelSet, EffectLabelUnset:
		return EffectKey(kind, target.Kind, target.Tracker, target.Repo, target.ID, valStr)
	case EffectReviewPut:
		head := fmt.Sprintf("%v", expect["head"])
		focus := fmt.Sprintf("%v", args["focus"])
		return EffectKey(kind, target.Repo, target.Branch, head, focus)
	case EffectMerge, EffectBranchUpdate:
		head := fmt.Sprintf("%v", expect["head"])
		return EffectKey(kind, target.Repo, target.Branch, head)
	case EffectCommentUpsert:
		slot := fmt.Sprintf("%v", args["slot"])
		return EffectKey(kind, target.Kind, target.Tracker, target.ID, slot)
	case EffectRunStart:
		node := fmt.Sprintf("%v", args["node"])
		head := ""
		if facts.PR != nil {
			head = facts.PR.Head
		}
		return EffectKey(kind, ev.Environment, facts.Task.Tracker, facts.Task.ID, node, head, fmt.Sprintf("%d", facts.Task.StageAttempts))
	default:
		return EffectKey(kind, target.Kind, target.Tracker, target.Repo, target.ID, valStr, ev.Key)
	}
}

func resolveMap(in map[string]any, facts Facts, ev Event) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = resolveValue(v, facts, ev)
	}
	return out
}

func resolveValue(v any, facts Facts, ev Event) any {
	switch tv := v.(type) {
	case string:
		if !strings.HasPrefix(tv, "$") {
			return tv
		}
		return lookupVar(tv[1:], facts, ev)
	case map[string]any:
		return resolveMap(tv, facts, ev)
	case []any:
		cp := make([]any, len(tv))
		for i, item := range tv {
			cp[i] = resolveValue(item, facts, ev)
		}
		return cp
	default:
		return v
	}
}

func lookupVar(path string, facts Facts, ev Event) any {
	switch path {
	case "task.id":
		return facts.Task.ID
	case "task.title":
		return facts.Task.Title
	case "task.stage":
		return facts.Task.Stage
	case "pr.head":
		if facts.PR != nil {
			return facts.PR.Head
		}
		return ""
	case "pr.branch":
		if facts.PR != nil {
			return facts.PR.Branch
		}
		return ""
	case "pr.repo":
		if facts.PR != nil {
			return facts.PR.Repo
		}
		return ""
	case "env.name":
		return facts.Env.Name
	case "env.write_repo":
		return facts.Env.WriteRepo
	case "run.note":
		if facts.Run != nil {
			return facts.Run.Note
		}
		return ""
	case "run.summary":
		if facts.Run != nil {
			return facts.Run.Summary
		}
		return ""
	case "run.reason":
		if facts.Run != nil {
			return facts.Run.Reason
		}
		return ""
	case "run.verdict":
		if facts.Run != nil {
			return facts.Run.Verdict
		}
		return ""
	case "run.questions":
		if facts.Run != nil {
			return facts.Run.Questions
		}
		return ""
	case "run.walkthrough":
		if facts.Run != nil {
			return facts.Run.Walkthrough
		}
		return ""
	case "run.message":
		if facts.Run != nil {
			return facts.Run.Message
		}
		return ""
	case "run.size_estimate":
		if facts.Run != nil {
			return facts.Run.SizeEstimate
		}
		return 0
	case "run.reviewers":
		if facts.Run != nil {
			return facts.Run.Reviewers
		}
		return nil
	case "run.children":
		if facts.Run != nil {
			return facts.Run.Children
		}
		return nil
	case "run.failing_check":
		if facts.Run != nil {
			return facts.Run.FailingCheck
		}
		return ""
	case "run.lessons":
		if facts.Run != nil {
			return facts.Run.Lessons
		}
		return nil
	}
	if strings.HasPrefix(path, "event.") {
		key := strings.TrimPrefix(path, "event.")
		if ev.Data != nil {
			if val, ok := ev.Data[key]; ok {
				return val
			}
		}
	}
	return "$" + path
}

// orderEffects places all remote/comment/label/PR effects first and stage.set strictly last (commit semantics).
func orderEffects(in []Effect) []Effect {
	if len(in) <= 1 {
		return in
	}
	var head, stages []Effect
	for _, ef := range in {
		if ef.Kind == EffectStageSet {
			stages = append(stages, ef)
		} else {
			head = append(head, ef)
		}
	}
	return append(head, stages...)
}
