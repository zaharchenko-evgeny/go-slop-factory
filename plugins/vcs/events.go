package vcs

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// events declares the pull request kinds. A merged or opened PR shows in the task's PR facts, so those kinds are pollable; pushes, reviews and CI runs are probed on every pass.
func events() []core.EventSpec {
	return []core.EventSpec{
		{Kind: EventPROpened, Description: "a pull request was opened", Pollable: true, Filters: []string{"is_pr_draft", "pr_author"}},
		{Kind: EventPRPush, Description: "commits were pushed to the pull request", Probed: true, Filters: []string{"is_pr_draft", "pr_author", "sender_type"}},
		{Kind: EventPRReviewed, Description: "a review was submitted", Probed: true, Filters: []string{"pr_author", "reviewer", "requested_reviewer", "review_state"}},
		{Kind: EventPRMerged, Description: "the pull request was merged", Pollable: true},
		{Kind: EventCIUpdated, Description: "a CI run finished", Probed: true, Filters: []string{"workflow_name", "job_name"}},
	}
}
