package runtimekit

import (
	"strings"
	"testing"
)

func TestFinalMessage(t *testing.T) {
	pi := strings.Join([]string{
		`{"type":"session","version":3}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"pondering"}]}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"first answer"}]}}`,
		`{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"first answer"}]}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"the last answer"}]}}`,
		`{"type":"agent_settled","aborted":false}`,
	}, "\n")
	claude := `{"type":"result","subtype":"success","result":"claude's final answer"}`
	codex := `{"type":"item.completed","item":{"type":"agent_message","text":"codex answer"}}`
	codexOld := `{"msg":{"type":"agent_message","message":"old codex answer"}}`

	for name, tc := range map[string]struct{ stdout, want string }{
		"pi jsonl":              {pi, "the last answer"},
		"claude result":         {claude, "claude's final answer"},
		"codex item":            {codex, "codex answer"},
		"codex legacy msg":      {codexOld, "old codex answer"},
		"plain text":            {"  findings on line one\nline two  ", "findings on line one\nline two"},
		"json without any text": {`{"type":"agent_start"}`, ""},
		"empty":                 {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := FinalMessage(tc.stdout); got != tc.want {
				t.Fatalf("FinalMessage = %q, want %q", got, tc.want)
			}
		})
	}

	long := strings.Repeat("x", maxFinalMessage+10)
	got := FinalMessage(long)
	if !strings.HasPrefix(got, strings.Repeat("x", maxFinalMessage)) || !strings.HasSuffix(got, "(truncated)") {
		t.Fatalf("long message not capped: len=%d", len(got))
	}
}
