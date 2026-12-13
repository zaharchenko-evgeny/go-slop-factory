package orchestratorkit

import (
	"strings"
	"testing"
)

func TestFollowupReportCarriesTheFinalMessage(t *testing.T) {
	piStream := strings.Join([]string{
		`{"type":"message_end","message":{"role":"user","content":"re-review the fix"}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"**Verdict: changes.** B1(c) is not fixed."}]}}`,
		`{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"**Verdict: changes.** B1(c) is not fixed."}]}}`,
	}, "\n")

	for name, tc := range map[string]struct {
		stdout string
		want   string
	}{
		"pi json stream": {piStream, "**Verdict: changes.** B1(c) is not fixed."},
		"plain text":     {"findings: the probe key collides\n", "findings: the probe key collides"},
		"json without text": {
			`{"type":"agent_settled","aborted":false}`,
			"",
		},
		"empty stdout": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			rep := followupReport("local-review", "changes", "", tc.stdout)
			if rep.Node != "local-review" || rep.Outcome != "changes" {
				t.Fatalf("report: %+v", rep)
			}
			if rep.Note != tc.want || rep.DataString("summary") != tc.want {
				t.Fatalf("note=%q summary=%q, want %q", rep.Note, rep.DataString("summary"), tc.want)
			}
		})
	}
}

func TestFollowupReportKeepsAnExplicitNote(t *testing.T) {
	rep := followupReport("local-review", "changes", "  explicit findings  ", "ignored stdout")
	if rep.Note != "explicit findings" || rep.DataString("summary") != "explicit findings" {
		t.Fatalf("note=%q summary=%q", rep.Note, rep.DataString("summary"))
	}
}
