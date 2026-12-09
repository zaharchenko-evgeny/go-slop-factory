package trackerkit

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// events declares the tracker kinds. Ticket and comment kinds are read from a task's facts, so they are pollable.
func events() []core.EventSpec {
	return []core.EventSpec{
		{Kind: EventLabelAdded, Description: "a label was added to the task", Data: map[string]string{"label": "the label"},
			Filters: []string{"label", "tag", "state", "assignee", "tagsAll", "tagsAny", "tagsNone"}},
		{Kind: EventTicketClosed, Description: "the ticket was closed", Pollable: true},
		{Kind: EventHumanComment, Description: "a person commented on the task", Pollable: true,
			Data: map[string]string{"comment_id": "comment id", "author": "comment author"}},
		{Kind: EventFieldSetRequested, Description: "a request to set a tracker field", Data: map[string]string{"field": "field name", "value": "new value"}},
		{Kind: EventStageSetRequested, Description: "a request to move the task to a stage", Data: map[string]string{"value": "stage"}},
		{Kind: EventLabelSetRequested, Description: "a request to set a label", Data: map[string]string{"value": "label"}},
		{Kind: EventLabelUnsetRequested, Description: "a request to remove a label", Data: map[string]string{"value": "label"}},
	}
}
