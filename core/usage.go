package core

import (
	"context"
	"fmt"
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
	TaskUsage(ctx context.Context, env string, task TaskRef) (TaskUsage, error)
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
	if limits.FixRounds > 0 && isFixNode(wf, nodeName) && facts.Run.FixRounds >= limits.FixRounds {
		return "fix_rounds",
			fmt.Sprintf("limit exceeded: fix_rounds %d >= %d", facts.Run.FixRounds, limits.FixRounds),
			true
	}
	return "", "", false
}

// TaskUsageOf aggregates run counts, fix rounds, tokens, and spend for one task using the canonical isFixNode rule.
func TaskUsageOf(wf *CompiledWorkflow, runs []RunRecord, tracker, taskID, env string) TaskUsage {
	var out TaskUsage
	for _, r := range runs {
		if r.State == RunStateCancelled {
			continue
		}
		if r.Tracker != tracker || r.TaskID != taskID {
			continue
		}
		if env != "" && r.Environment != "" && r.Environment != env {
			continue
		}
		out.AgentRuns++
		if isFixNode(wf, r.Node) {
			out.FixRounds++
		}
		out.TokensIn += r.Usage.InputTokens
		out.TokensOut += r.Usage.OutputTokens
		out.CostUSD += r.Usage.CostUSD
	}
	return out
}

func isFixNode(wf *CompiledWorkflow, nodeName string) bool {
	if nodeName == "fix" {
		return true
	}
	if wf != nil {
		if node, ok := wf.Definition.Workflow.Nodes[nodeName]; ok {
			if mode, _ := node.Settings["mode"].(string); mode == "fix" {
				return true
			}
		}
	}
	return false
}

func limitBlockedEffects(wf *CompiledWorkflow, facts Facts, limitKind, reason string) []Effect {
	target := Ref{Kind: "task", Tracker: facts.Task.Tracker, ID: facts.Task.ID}
	out := []Effect{{
		Key:    EffectKey("comment.upsert", target.Kind, target.Tracker, target.ID, "limit"),
		Kind:   "comment.upsert",
		Target: target,
		Args: map[string]any{
			"slot":  "limit",
			"body":  reason,
			"limit": limitKind,
		},
	}}
	if _, hasBlocked := wf.Stages["blocked"]; hasBlocked && facts.Task.Stage != "blocked" && wf.Stages[facts.Task.Stage].Kind != StageFinal {
		out = append(out, Effect{
			Key:    EffectKey(EffectStageSet, target.Tracker, target.ID, "blocked"),
			Kind:   EffectStageSet,
			Target: target,
			Args:   map[string]any{"value": "blocked", "reason": reason},
		})
	}
	return out
}
