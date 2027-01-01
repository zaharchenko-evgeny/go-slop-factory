package vcs

import (
	"context"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// EventPoller is an optional interface of a VCS whose event source reports every change of a pull request.
type EventPoller interface {
	PollEvents(ctx context.Context, repo core.RepoSpec, since time.Time) ([]core.Event, error)
}

// Watched implements core.Watcher. Checks that run outside the host's own CI and the search for
// conflicts end without an event, so until they do the pull request has to be read again.
func (rt *Runtime) Watched(envName string, facts core.Facts) ([]core.TaskRef, bool) {
	env := rt.cw.Definition.Factory.Environments[envName]
	_, v, ok := rt.Resolve(envName)
	if !ok || len(env.WriteRepos()) == 0 {
		return nil, true
	}
	if _, ok := v.(EventPoller); !ok {
		return nil, false
	}
	pr := PRFromFacts(facts)
	if pr != nil && pr.Settling {
		return nil, false
	}
	return nil, pr == nil || pr.CI == "green" || pr.CI == "red" || pr.CI == "none" && pr.CIMode == CIModeNone
}

// events declares the pull request kinds. A merged or opened PR shows in the task's PR facts, so those kinds are pollable; pushes, reviews and CI runs are probed on every pass.
func events() []core.EventSpec {
	return []core.EventSpec{
		{Kind: EventPROpened, Description: "a pull request was opened", Pollable: true, Filters: []string{"is_pr_draft", "pr_author"}},
		{Kind: EventPRPush, Description: "commits were pushed to the pull request", Probed: true, Filters: []string{"is_pr_draft", "pr_author", "sender_type"}},
		{Kind: EventPRReviewed, Description: "a review was submitted", Probed: true, Filters: []string{"pr_author", "reviewer", "requested_reviewer", "review_state"}},
		{Kind: EventPRMerged, Description: "the pull request was merged", Pollable: true},
		{Kind: EventPRUpdated, Description: "something else about the pull request changed: a comment, a label, a CI run that passed"},
		{Kind: EventCIUpdated, Description: "a CI run finished", Probed: true, Filters: []string{"workflow_name", "job_name"}},
	}
}
