package runtimekit

import (
	"encoding/json"
	"strings"
)

// maxFinalMessage bounds what a followup verdict carries into a task comment.
const maxFinalMessage = 8000

// FinalMessage returns the agent's last message from a harness stdout stream. JSON harnesses
// (pi, claude, codex) wrap text in envelopes, so their stdout is never used raw; a plain-text
// harness contributes its trimmed stdout.
func FinalMessage(stdout string) string {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return ""
	}
	if !strings.HasPrefix(firstNonBlankLine(trimmed), "{") {
		return truncateMessage(trimmed)
	}
	var last string
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if text := envelopeText(ev); text != "" {
			last = text
		}
	}
	return truncateMessage(last)
}

func firstNonBlankLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

func envelopeText(ev map[string]any) string {
	kind, _ := ev["type"].(string)
	switch kind {
	case "result":
		s, _ := ev["result"].(string)
		return s
	case "message_end", "turn_end", "assistant":
		msg, _ := ev["message"].(map[string]any)
		if msg == nil || msg["role"] != "assistant" {
			return ""
		}
		return contentText(msg["content"])
	case "item.completed":
		item, _ := ev["item"].(map[string]any)
		if item != nil && item["type"] == "agent_message" {
			s, _ := item["text"].(string)
			return s
		}
	}
	if msg, ok := ev["msg"].(map[string]any); ok && msg["type"] == "agent_message" {
		s, _ := msg["message"].(string)
		return s
	}
	return ""
}

func contentText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, raw := range c {
			block, _ := raw.(map[string]any)
			if block == nil || block["type"] != "text" {
				continue
			}
			if s, _ := block["text"].(string); strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func truncateMessage(s string) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxFinalMessage {
		return s
	}
	return string(r[:maxFinalMessage]) + "\n\n… (truncated)"
}
