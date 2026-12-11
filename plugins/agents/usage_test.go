package agents_test

import (
	"math"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/agents"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestAgentsParseUsageAcrossFormats(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(agents.Plugin()); err != nil {
		t.Fatalf("Register: %v", err)
	}

	getParser := func(name string) runtimekit.UsageParser {
		t.Helper()
		a, ok := runtimekit.LookupAgent(reg, name)
		if !ok {
			t.Fatalf("missing agent %q", name)
		}
		p, ok := a.(runtimekit.UsageParser)
		if !ok {
			t.Fatalf("agent %q does not implement UsageParser", name)
		}
		return p
	}

	t.Run("claude single JSON result", func(t *testing.T) {
		p := getParser("claude")
		u, ok := p.ParseUsage(runtimekit.RunOutput{
			Stdout: `{"type":"result","total_cost_usd":0.42,"usage":{"input_tokens":1200,"output_tokens":300,"cache_read_input_tokens":500,"cache_creation_input_tokens":200}}`,
		})
		if !ok || u.InputTokens != 1200 || u.OutputTokens != 300 || u.CacheTokens != 700 || math.Abs(u.CostUSD-0.42) > 1e-9 {
			t.Fatalf("unexpected usage: ok=%v u=%+v", ok, u)
		}
	})

	t.Run("codex multi-line JSONL sums turns", func(t *testing.T) {
		p := getParser("codex")
		stdout := "{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":100,\"cached_input_tokens\":20,\"output_tokens\":50},\"cost_usd\":0.10}\n" +
			"{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":200,\"cached_input_tokens\":30,\"output_tokens\":75},\"cost_usd\":0.15}\n"
		u, ok := p.ParseUsage(runtimekit.RunOutput{Stdout: stdout})
		if !ok || u.InputTokens != 300 || u.CacheTokens != 50 || u.OutputTokens != 125 || math.Abs(u.CostUSD-0.25) > 1e-9 {
			t.Fatalf("unexpected usage: ok=%v u=%+v", ok, u)
		}
	})

	t.Run("pi JSONL with nested cost total", func(t *testing.T) {
		p := getParser("pi")
		stdout := `{"type":"message","message":{"usage":{"input":400,"output":90,"cacheRead":1000,"cost":{"total":0.035}}}}`
		u, ok := p.ParseUsage(runtimekit.RunOutput{Stdout: stdout})
		if !ok || u.InputTokens != 400 || u.OutputTokens != 90 || u.CacheTokens != 1000 || math.Abs(u.CostUSD-0.035) > 1e-9 {
			t.Fatalf("unexpected usage: ok=%v u=%+v", ok, u)
		}
	})

	t.Run("pi --mode json counts message_end and compaction_end without double counting deltas or turn_end", func(t *testing.T) {
		p := getParser("pi")
		stdout := strings.Join([]string{
			`{"type":"session","version":3,"id":"sess-1"}`,
			`{"type":"agent_start"}`,
			`{"type":"turn_start"}`,
			`{"type":"message_start","message":{"role":"user","content":"hi"}}`,
			`{"type":"message_end","message":{"role":"user","content":"hi"}}`,
			`{"type":"message_start","message":{"role":"assistant","usage":{"input":10,"output":0,"cost":{"total":0.001}}}}`,
			`{"type":"message_update","usage":{"input":100,"output":10,"cacheRead":50,"cacheWrite":25,"cost":{"total":0.01}},"assistantMessageEvent":{"type":"text_delta","delta":"hel"}}`,
			`{"type":"message_update","usage":{"input":100,"output":40,"cacheRead":50,"cacheWrite":25,"cost":{"total":0.03}},"assistantMessageEvent":{"type":"text_delta","delta":"lo"}}`,
			`{"type":"message_end","message":{"role":"assistant","usage":{"input":100,"output":40,"cacheRead":50,"cacheWrite":25,"cost":{"total":0.03}}}}`,
			`{"type":"turn_end","message":{"role":"assistant","usage":{"input":100,"output":40,"cacheRead":50,"cacheWrite":25,"cost":{"total":0.03}}},"toolResults":[]}`,
			`{"type":"compaction_end","reason":"threshold","result":{"summary":"...","usage":{"input":500,"output":60,"cacheRead":100,"cacheWrite":0,"cost":{"total":0.02}}}}`,
			`{"type":"message_end","message":{"role":"assistant","usage":{"input":200,"output":80,"cacheRead":300,"cacheWrite":10,"cost":{"total":0.05}}}}`,
			`{"type":"turn_end","message":{"role":"assistant","usage":{"input":200,"output":80,"cacheRead":300,"cacheWrite":10,"cost":{"total":0.05}}},"toolResults":[]}`,
			`{"type":"agent_end","messages":[]}`,
			`{"type":"agent_settled","aborted":false}`,
		}, "\n")
		u, ok := p.ParseUsage(runtimekit.RunOutput{Stdout: stdout})
		if !ok || u.InputTokens != 800 || u.OutputTokens != 180 || u.CacheTokens != 485 || math.Abs(u.CostUSD-0.10) > 1e-9 {
			t.Fatalf("unexpected pi stream usage: ok=%v u=%+v", ok, u)
		}
	})

	t.Run("summary envelope wins over earlier turn events", func(t *testing.T) {
		p := getParser("claude")
		stdout := "{\"type\":\"assistant\",\"usage\":{\"input_tokens\":100,\"output_tokens\":20}}\n" +
			"{\"type\":\"result\",\"total_cost_usd\":0.50,\"usage\":{\"input_tokens\":100,\"output_tokens\":20}}\n"
		u, ok := p.ParseUsage(runtimekit.RunOutput{Stdout: stdout})
		if !ok || u.InputTokens != 100 || u.OutputTokens != 20 || math.Abs(u.CostUSD-0.50) > 1e-9 {
			t.Fatalf("summary must not double-count earlier events: ok=%v u=%+v", ok, u)
		}
	})

	t.Run("plain text returns false", func(t *testing.T) {
		p := getParser("claude")
		if _, ok := p.ParseUsage(runtimekit.RunOutput{Stdout: "all tests passed\n"}); ok {
			t.Fatal("expected false for plain text output")
		}
	})

	t.Run("command honors existing usage and stderr", func(t *testing.T) {
		p := getParser("command")
		if u, ok := p.ParseUsage(runtimekit.RunOutput{Usage: core.RunUsage{InputTokens: 12, CostUSD: 0.01}}); !ok || u.InputTokens != 12 {
			t.Fatalf("existing usage: ok=%v u=%+v", ok, u)
		}
		if u, ok := p.ParseUsage(runtimekit.RunOutput{Stderr: `{"type":"result","total_cost_usd":0.15,"usage":{"input_tokens":50,"output_tokens":10}}`}); !ok || u.InputTokens != 50 || math.Abs(u.CostUSD-0.15) > 1e-9 {
			t.Fatalf("stderr usage: ok=%v u=%+v", ok, u)
		}
	})
}
