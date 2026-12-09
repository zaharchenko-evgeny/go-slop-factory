package trackerkit

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// DomainName is the name of the tracker domain, the owner of the tracker event kinds.
const DomainName = "trackerkit"

// events declares the tracker kinds. Ticket and comment kinds are read from a task's facts, so they are pollable;
// a new comment also wakes a waiting stage and a label is probed on every pass.
func events() []core.EventSpec {
	return []core.EventSpec{
		{Kind: EventLabelAdded, Description: "a label was added to the task", Probed: true, Data: map[string]string{"label": "the label"},
			Filters: []string{"label", "tag", "state", "assignee", "tagsAll", "tagsAny", "tagsNone"}},
		{Kind: EventTicketClosed, Description: "the ticket was closed", Pollable: true},
		{Kind: EventHumanComment, Description: "a person commented on the task", WakesWaiting: true,
			Data: map[string]string{"comment_id": "comment id", "author": "comment author"}},
		{Kind: EventFieldSetRequested, Description: "a request to set a tracker field", Data: map[string]string{"field": "field name", "value": "new value"}},
		{Kind: EventStageSetRequested, Description: "a request to move the task to a stage", Data: map[string]string{"value": "stage"}},
		{Kind: EventLabelSetRequested, Description: "a request to set a label", Data: map[string]string{"value": "label"}},
		{Kind: EventLabelUnsetRequested, Description: "a request to remove a label", Data: map[string]string{"value": "label"}},
	}
}
