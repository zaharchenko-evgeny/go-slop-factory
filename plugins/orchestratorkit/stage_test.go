package orchestratorkit

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func TestFormatTaskPromptSectionIncludesTitleBodyAndComments(t *testing.T) {
	tf := core.TaskFacts{
		Tracker: "local",
		ID:      "T-1",
		Title:   "Fix LME-1853",
		Stage:   "triage",
		Fields:  map[string]string{"env": "jbeval"},
	}
	trackerkit.SetTaskData(&tf, trackerkit.TaskInfo{
		Body:   "Reproduce and fix the timeout in runner.",
		Labels: []string{"risk:low"},
		Comments: []trackerkit.Comment{
			{ID: "c1", Author: "factory", IsBot: true, Body: "Which repo?"},
			{ID: "c2", Author: "evgenii", IsBot: false, Body: "jbeval"},
		},
	})
	facts := core.Facts{Task: tf}
	vcs.SetPRFacts(&facts, &vcs.PRFacts{Number: 42, URL: "https://github.com/o/r/pull/42", Branch: "ez/T-1", Head: "abc123", CI: "green", UnresolvedThreads: 1})

	got := formatTaskPromptSection(facts)
	for _, want := range []string{
		"`local:T-1`",
		"Fix LME-1853",
		"risk:low",
		"env=jbeval",
		"#42 https://github.com/o/r/pull/42",
		"unresolved_threads=1",
		"Reproduce and fix the timeout in runner.",
		"[c1 factory (bot)]",
		"[c2 evgenii (human)]",
		"jbeval",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("formatTaskPromptSection missing %q:\n%s", want, got)
		}
	}
}
