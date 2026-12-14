package askkit

import (
	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// AskPromptData exposes an AskPolicy as a template-friendly map for prompts and JSON output.
func AskPromptData(p AskPolicy, surface string) map[string]any {
	return map[string]any{
		"enabled":          p.Enabled,
		"channels":         p.Channels,
		"wait_timeout":     FormatDuration(p.WaitTimeout),
		"poll_interval":    FormatDuration(p.PollInterval),
		"fallback_outcome": p.FallbackOutcome,
		"example_cmd":      AskCommandExample(p, surface),
		"send_cmd":         AskSendExample(p, surface),
	}
}

// NodeAsk is the ask guidance of the generated node instructions, nil when the node may not ask. Its
// command names no surface: inside a run FACTORY_SURFACE binds it.
func NodeAsk(def core.Definition, envName, nodeName string) *runtimekit.NodeAsk {
	p, err := ResolveAskPolicy(def, envName, nodeName)
	if err != nil || !p.Enabled {
		return nil
	}
	return &runtimekit.NodeAsk{Command: AskCommandExample(p, ""), FallbackOutcome: p.FallbackOutcome}
}

// PromptEntry is the ask entry of the `factory begin` report: the policy when the node may ask, nil
// otherwise. A nil entry keeps the ask fact namespace out of the report.
func PromptEntry(def core.Definition, envName, nodeName, surface string) any {
	p, err := ResolveAskPolicy(def, envName, nodeName)
	if err != nil || !p.Enabled {
		return nil
	}
	return AskPromptData(p, surface)
}
