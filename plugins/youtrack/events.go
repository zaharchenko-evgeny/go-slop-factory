package youtrack

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// events declares the YouTrack event names a hosting surface subscribes to (mapTrigger).
func events() []core.EventSpec {
	return []core.EventSpec{
		{Kind: "issueUpdated", Description: "YouTrack issueUpdated trigger", Filters: triggerFilters},
		{Kind: "issueCreated", Description: "YouTrack issueCreated trigger", Filters: triggerFilters},
	}
}
