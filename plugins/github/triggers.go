package github

import (
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

var triggerFilters = []string{"is_pr_draft", "label", "review_state", "reviewer", "pr_author", "requested_reviewer", "workflow_name", "job_name"}

var triggerEvents = map[string]string{
	vcs.EventPROpened:   "pull_request.opened",
	vcs.EventPRPush:     "pull_request.synchronize",
	vcs.EventPRReviewed: "pull_request_review.submitted",
	vcs.EventPRMerged:   "pull_request.merged",
	vcs.EventCIUpdated:  "workflow_run.failed",
}

// nativeTriggerPrefixes are GitHub's own event families, passed through as they are.
var nativeTriggerPrefixes = []string{"pull_request.", "pull_request_review.", "workflow_run.", "workflow_job.", "issues.", "issue_comment."}

// registerMappers registers mapTrigger for the kinds GitHub hosts: the kernel's stage.changed, the
// tracker's label.added, comment.by_person and ticket.closed, the VCS's pull request kinds and GitHub's own families, on both adapters.
func registerMappers(r *core.Registry) {
	for _, domain := range []string{core.DomainCore, trackerkit.DomainName, vcs.ExtensionName, "github"} {
		for _, adapter := range []string{trackerAdapter, vcsAdapter} {
			triggerkit.Register(r, domain, adapter, mapTrigger)
		}
	}
}

// mapTrigger turns a workflow event into the GitHub events a hosting surface subscribes to. It
// serves both the tracker side (issues) and the VCS side (pull requests) of GitHub.
func mapTrigger(req triggerkit.Request) ([]triggerkit.Native, bool) {
	f := triggerkit.Pick(req.Filters, triggerFilters...)
	if t, ok := triggerEvents[req.Event]; ok {
		return triggerkit.One(vcsAdapter, t, f), true
	}
	switch req.Event {
	case trackerkit.EventLabelAdded:
		if req.Via == triggerkit.ViaTracker {
			return triggerkit.One(vcsAdapter, "issues.labeled", f), true
		}
		return triggerkit.One(vcsAdapter, "pull_request.labeled", f), true
	case trackerkit.EventHumanComment, trackerkit.EventTicketClosed:
		if req.Via != triggerkit.ViaTracker {
			return nil, false // these are the tracker's kinds; a GitHub VCS under another tracker sees none
		}
		// issue_comment.created also fires for bot comments and for pull request comments; the
		// node's `when` reads facts at begin, so it is the guard that decides who may start the node.
		if req.Event == trackerkit.EventTicketClosed {
			return triggerkit.One(vcsAdapter, "issues.closed", f), true
		}
		return triggerkit.One(vcsAdapter, "issue_comment.created", f), true
	case core.EventStageChanged:
		if req.Via != triggerkit.ViaTracker {
			return nil, false // stages live in the tracker; a GitHub VCS under another tracker sees none
		}
		if f["label"] == "" && req.Tracker.LabelPrefix != "" {
			f["label"] = req.Tracker.LabelPrefix // substring match: any stage label
		}
		return triggerkit.One(vcsAdapter, "issues.labeled", f), true
	}
	for _, p := range nativeTriggerPrefixes {
		if strings.HasPrefix(req.Event, p) {
			if strings.HasPrefix(p, "issues") && req.Via != triggerkit.ViaTracker {
				return nil, false
			}
			return triggerkit.One(vcsAdapter, req.Event, f), true
		}
	}
	return nil, false
}
