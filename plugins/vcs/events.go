package vcs

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// events declares the pull request kinds. A merged or opened PR shows in the task's PR facts, so those kinds are pollable.
func events() []core.EventSpec {
	return []core.EventSpec{
		{Kind: EventPROpened, Description: "a pull request was opened", Pollable: true, Filters: []string{"is_pr_draft", "pr_author"}},
		{Kind: EventPRPush, Description: "commits were pushed to the pull request"},
		{Kind: EventPRReviewed, Description: "a review was submitted", Filters: []string{"reviewer", "requested_reviewer", "review_state"}},
		{Kind: EventPRMerged, Description: "the pull request was merged", Pollable: true},
		{Kind: EventCIUpdated, Description: "a CI run finished", Filters: []string{"workflow_name", "job_name"}},
	}
}
