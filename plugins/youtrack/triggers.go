package youtrack

import (
	"maps"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

var triggerFilters = []string{"state", "tag", "tagAdded", "assignee", "projectShortName", "summary", "summaryMatch", "tagsAll", "tagsAny", "tagsNone"}

// mapTrigger turns a workflow event into the YouTrack events a hosting surface subscribes to.
func mapTrigger(req triggerkit.Request) ([]triggerkit.Native, bool) {
	f := triggerkit.Pick(req.Filters, triggerFilters...)
	if f["projectShortName"] == "" && req.Tracker.Project != "" {
		f["projectShortName"] = req.Tracker.Project
	}
	for k, v := range req.Scope {
		if v != "" && f[k] == "" {
			f[k] = v
		}
	}
	if f["tagAdded"] == "" && f["tag"] != "" {
		f["tagAdded"] = f["tag"]
		delete(f, "tag")
	}
	switch req.Event {
	case core.EventStageChanged:
		if f["tagAdded"] == "" && len(req.Stages) > 0 {
			return issueUpdatedPerTag(f, req.Tracker.LabelPrefix, req.Stages), true
		}
		return triggerkit.One(adapter, "issueUpdated", f), true
	case core.EventManual, "issueUpdated":
		return triggerkit.One(adapter, "issueUpdated", f), true
	case trackerkit.EventLabelAdded:
		if f["tagAdded"] == "" && req.Filters["label"] != "" {
			f["tagAdded"] = req.Filters["label"]
		}
		if f["tagAdded"] == "" && len(req.Labels) > 0 {
			return issueUpdatedPerTag(f, "", req.Labels), true
		}
		return triggerkit.One(adapter, "issueUpdated", f), true
	case "issueCreated":
		return triggerkit.One(adapter, "issueCreated", f), true
	}
	return nil, false
}

func issueUpdatedPerTag(base map[string]string, prefix string, values []string) []triggerkit.Native {
	out := make([]triggerkit.Native, 0, len(values))
	for _, v := range values {
		m := maps.Clone(base)
		if m == nil {
			m = map[string]string{}
		}
		m["tagAdded"] = prefix + v
		out = append(out, triggerkit.Native{Source: adapter, Type: "issueUpdated", Filters: m})
	}
	return out
}
