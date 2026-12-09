package youtrack

import (
	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

var triggerFilters = []string{"state", "tag", "assignee", "projectShortName", "summary", "summaryMatch", "tagsAll", "tagsAny", "tagsNone"}

// mapTrigger turns a workflow event into the YouTrack events a hosting surface subscribes to.
func mapTrigger(req triggerkit.Request) ([]triggerkit.Native, bool) {
	f := triggerkit.Pick(req.Filters, triggerFilters...)
	if f["projectShortName"] == "" && req.Tracker.Project != "" {
		f["projectShortName"] = req.Tracker.Project
	}
	switch req.Event {
	case core.EventStageChanged, core.EventManual, "issueUpdated":
		return triggerkit.One(adapter, "issueUpdated", f), true
	case trackerkit.EventLabelAdded:
		if f["tag"] == "" && req.Filters["label"] != "" {
			f["tag"] = req.Filters["label"]
		}
		return triggerkit.One(adapter, "issueUpdated", f), true
	case "issueCreated":
		return triggerkit.One(adapter, "issueCreated", f), true
	}
	return nil, false
}
