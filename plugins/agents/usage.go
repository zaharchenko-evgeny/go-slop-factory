package agents

import (
	"encoding/json"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

var _ runtimekit.UsageParser = harness{}
var _ runtimekit.UsageParser = command{}

func parseRunUsage(out runtimekit.RunOutput, checkStderr bool) (core.RunUsage, bool) {
	if !out.Usage.IsZero() {
		return out.Usage, true
	}
	if u, ok := parseUsageText(out.Stdout); ok {
		return u, true
	}
	if checkStderr {
		return parseUsageText(out.Stderr)
	}
	return core.RunUsage{}, false
}

func (command) ParseUsage(out runtimekit.RunOutput) (core.RunUsage, bool) {
	return parseRunUsage(out, true)
}

// ParseUsage extracts token counts and dollar spend from JSON or JSONL CLI output.
// A final summary envelope (type == "result") wins over streamed turn events so usage is not double-counted.
func (h harness) ParseUsage(out runtimekit.RunOutput) (core.RunUsage, bool) {
	return parseRunUsage(out, h.name != "shell")
}

func parseUsageText(text string) (core.RunUsage, bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return core.RunUsage{}, false
	}
	// Fast path: whole output is one JSON object.
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		if u, ok, _ := extractUsageJSON([]byte(trimmed)); ok {
			return u, true
		}
	}
	var sum core.RunUsage
	var sawAny bool
	var summary core.RunUsage
	var sawSummary bool

	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") || !strings.HasSuffix(line, "}") {
			continue
		}
		u, ok, isSummary := extractUsageJSON([]byte(line))
		if !ok {
			continue
		}
		if isSummary {
			summary = u
			sawSummary = true
			continue
		}
		sum.InputTokens += u.InputTokens
		sum.OutputTokens += u.OutputTokens
		sum.CacheTokens += u.CacheTokens
		sum.CostUSD += u.CostUSD
		sawAny = true
	}
	if sawSummary {
		return summary, true
	}
	return sum, sawAny
}

func extractUsageJSON(raw []byte) (core.RunUsage, bool, bool) {
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return core.RunUsage{}, false, false
	}
	kind, _ := top["type"].(string)
	// Pi emits cumulative streaming deltas on message_update, empty messages on message_start,
	// and repeats the completed message on turn_end; message_end is authoritative.
	switch kind {
	case "message_start", "message_update", "turn_end":
		return core.RunUsage{}, false, false
	}
	isSummary := kind == "result" || kind == "summary" || kind == "run.completed"

	// Some envelopes nest usage under "message" (pi message_end / session JSONL) or "result" (pi compaction_end).
	usageObj, _ := top["usage"].(map[string]any)
	if usageObj == nil {
		if msg, ok := top["message"].(map[string]any); ok {
			usageObj, _ = msg["usage"].(map[string]any)
		}
	}
	if usageObj == nil {
		if res, ok := top["result"].(map[string]any); ok {
			usageObj, _ = res["usage"].(map[string]any)
		}
	}
	var u core.RunUsage
	u.CostUSD = firstFloat(top, "total_cost_usd", "cost_usd")
	if u.CostUSD == 0 {
		if costObj, ok := top["cost"].(map[string]any); ok {
			u.CostUSD = firstFloat(costObj, "total", "usd")
		}
	}
	if usageObj != nil {
		u.InputTokens = firstInt64(usageObj, "input_tokens", "input", "prompt_tokens")
		u.OutputTokens = firstInt64(usageObj, "output_tokens", "output", "completion_tokens")
		u.CacheTokens = firstInt64(usageObj, "cache_read_input_tokens", "cached_input_tokens", "cacheRead", "cache_tokens") +
			firstInt64(usageObj, "cache_creation_input_tokens", "cacheWrite")
		if u.CostUSD == 0 {
			u.CostUSD = firstFloat(usageObj, "total_cost_usd", "cost_usd")
			if u.CostUSD == 0 {
				if costObj, ok := usageObj["cost"].(map[string]any); ok {
					u.CostUSD = firstFloat(costObj, "total", "usd")
				}
			}
		}
	} else {
		u.InputTokens = firstInt64(top, "input_tokens", "prompt_tokens")
		u.OutputTokens = firstInt64(top, "output_tokens", "completion_tokens")
		u.CacheTokens = firstInt64(top, "cache_read_input_tokens", "cached_input_tokens", "cache_tokens") +
			firstInt64(top, "cache_creation_input_tokens", "cacheWrite")
	}

	return u, !u.IsZero(), isSummary
}

func firstInt64(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok && v > 0 {
			return int64(v)
		}
	}
	return 0
}

func firstFloat(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok && v > 0 {
			return v
		}
	}
	return 0
}
