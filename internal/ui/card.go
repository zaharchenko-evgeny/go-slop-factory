package ui

import (
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func card(f core.Facts, env string, cw *core.CompiledWorkflow, now time.Time, waits []Wait) TaskCard {
	t := f.Task
	c := TaskCard{
		Tracker: t.Tracker, ID: t.ID, Environment: env, Title: t.Title, Stage: t.Stage,
		Labels: nonNil(trackerkit.Labels(t)), Assignee: trackerkit.Assignee(t), URL: t.URL,
		NeedsReply: needsReply(waits), WaitingOn: waits,
	}
	if !t.StageSince.IsZero() {
		since := t.StageSince
		c.StageSince = &since
		c.StageAgeMinutes = now.Sub(since).Minutes()
	}
	if st, ok := cw.Stages[t.Stage]; ok && st.Kind == core.StageWorking {
		c.TimeoutMinutes = st.Timeout.Minutes()
		c.Overdue = c.StageSince != nil && !asksForDecision(waits) && now.Sub(*c.StageSince) > st.Timeout
	}
	if pr := vcs.PRFromFacts(f); pr != nil {
		c.PR = &PRSummary{Number: pr.Number, CI: pr.CI, Head: pr.Head, URL: pr.URL}
	}
	return c
}
