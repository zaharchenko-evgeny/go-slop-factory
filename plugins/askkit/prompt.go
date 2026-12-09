package askkit

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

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

// PromptEntry is the ask entry of prompt data: the policy when the node may ask, nil otherwise.
// A nil entry keeps the ask fact namespace out of the prompt data.
func PromptEntry(def core.Definition, envName, nodeName, surface string) any {
	p, err := ResolveAskPolicy(def, envName, nodeName)
	if err != nil || !p.Enabled {
		return nil
	}
	return AskPromptData(p, surface)
}
