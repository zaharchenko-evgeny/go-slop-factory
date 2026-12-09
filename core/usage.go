package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// TaskUsage aggregates run counts, token totals, and dollar spend for one task.
type TaskUsage struct {
	AgentRuns int     `json:"agent_runs"`
	FixRounds int     `json:"fix_rounds"`
	TokensIn  int64   `json:"tokens_in,omitempty"`
	TokensOut int64   `json:"tokens_out,omitempty"`
	CostUSD   float64 `json:"cost_usd,omitempty"`
}

// UsageParser is optionally implemented by local Agent adapters that extract token and dollar usage from RunOutput.
type UsageParser interface {
	ParseUsage(out RunOutput) (RunUsage, bool)
}

// UsageRecorder is optionally implemented by a Journal that persists RunUsage for a finished run.
type UsageRecorder interface {
	RecordRunUsage(ctx context.Context, id RunID, usage RunUsage) error
}

// RunStatsConfig configures a pluggable RunStatsProvider.
type RunStatsConfig struct {
	Path  string         // storage path (e.g. sqlite journal path)
	Extra map[string]any // provider-specific options (e.g. base_url, project_id, token_env)
}

// RunStatsProvider reads accumulated task run counts and spend for cap enforcement.
type RunStatsProvider interface {
	Name() string
	TaskUsage(ctx context.Context, env string, task TaskRef, fixNodes []string) (TaskUsage, error)
}

func checkRunLimits(wf *CompiledWorkflow, facts Facts, eff Effect) (kind, reason string, exceeded bool) {
	if wf == nil || facts.Run == nil {
		return "", "", false
	}
	limits := wf.Definition.Workflow.Settings.Limits
	if !limits.HasUsageCaps() {
		return "", "", false
	}
	if limits.MaxCostUSDPerTicket > 0 && facts.Run.CostUSD >= limits.MaxCostUSDPerTicket {
		return "max_cost_usd_per_ticket",
			fmt.Sprintf("limit exceeded: cost_usd %.4f >= %.4f", facts.Run.CostUSD, limits.MaxCostUSDPerTicket),
			true
	}
	if limits.AgentRunsPerTicket > 0 && facts.Run.AgentRuns >= limits.AgentRunsPerTicket {
		return "agent_runs_per_ticket",
			fmt.Sprintf("limit exceeded: agent_runs %d >= %d", facts.Run.AgentRuns, limits.AgentRunsPerTicket),
			true
	}
	nodeName, _ := eff.Args["node"].(string)
	if limits.FixRounds > 0 && slices.Contains(limits.FixNodes, nodeName) && facts.Run.FixRounds >= limits.FixRounds {
		return "fix_rounds",
			fmt.Sprintf("limit exceeded: fix_rounds %d >= %d", facts.Run.FixRounds, limits.FixRounds),
			true
	}
	return "", "", false
}

func limitEffects(wf *CompiledWorkflow, facts Facts, ev Event, kind, reason string) []Effect {
	if facts.Task.ID == "" || wf.Stages[facts.Task.Stage].Kind == StageFinal || len(wf.limitEffects) == 0 {
		return nil
	}
	facts.Extras = maps.Clone(facts.Extras)
	if facts.Extras == nil {
		facts.Extras = map[string]any{}
	}
	facts.Extras["limit"] = map[string]any{"kind": kind, "reason": reason}
	effects := make([]Effect, 0, len(wf.limitEffects))
	for _, spec := range wf.limitEffects {
		eff := instantiateEffect(wf, spec, facts, ev)
		if stage, ok := eff.Args["value"].(string); eff.Kind == EffectStageSet && ok && stage == facts.Task.Stage {
			continue
		}
		effects = append(effects, eff)
	}
	return effects
}

// NeedsRunStats reports whether the workflow uses cumulative usage.
func (wf *CompiledWorkflow) NeedsRunStats() bool {
	if wf == nil {
		return false
	}
	return wf.needsRunStats
}

func (wf *CompiledWorkflow) usesRunStats(celUsesRun bool) bool {
	if wf.Definition.Workflow.Settings.Limits.HasUsageCaps() || celUsesRun {
		return true
	}
	effectUsesRun := func(eff CompiledEffect) bool {
		if hasRunReference(eff.Args) || hasRunReference(eff.Expect) {
			return true
		}
		for path := range eff.Expect {
			if path == "run" || strings.HasPrefix(path, "run.") ||
				strings.HasPrefix(wf.PreconditionAliases[path], "run.") {
				return true
			}
		}
		return false
	}
	for _, rule := range wf.Rules {
		for _, eff := range rule.Do {
			if effectUsesRun(eff) {
				return true
			}
		}
	}
	for _, eff := range wf.limitEffects {
		if effectUsesRun(eff) {
			return true
		}
	}
	return false
}

func hasRunReference(value any) bool {
	found := false
	walkStrings(value, func(s string) {
		if s == "$run" || strings.HasPrefix(s, "$run.") {
			found = true
		}
	})
	return found
}

// walkStrings calls fn for every string inside nested maps and slices of v.
func walkStrings(v any, fn func(string)) {
	switch tv := v.(type) {
	case string:
		fn(tv)
	case map[string]any:
		for _, mv := range tv {
			walkStrings(mv, fn)
		}
	case []any:
		for _, item := range tv {
			walkStrings(item, fn)
		}
	}
}
