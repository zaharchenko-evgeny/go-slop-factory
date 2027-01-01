package vcs

import (
	"maps"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Review records a code review pinned to a commit head and focus.
type Review struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	IsBot     bool      `json:"is_bot"`
	Verdict   string    `json:"verdict"` // "approve", "request_changes", "comment"
	Focus     string    `json:"focus,omitempty"`
	Head      string    `json:"head"`
	Body      string    `json:"body,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Agent is the agent whose verdict the factory posted with review.put.
	Agent string `json:"agent,omitempty"`
	// Outsider means the host says that the author has no access to the repository. Such a review
	// counts in no other field of PRFacts.
	Outsider bool `json:"outsider,omitempty"`
}

// Target attributes of review.put: the node whose outcome posts the review, and its agent.
const (
	attrNode  = "node"
	attrAgent = "agent"
)

// ReviewAgent names the agent whose verdict a review.put carries, "" when no agent gave it. The
// outcome of a run says whose it is, so an author cannot claim another agent.
func ReviewAgent(eff core.Effect) string { return eff.Target.Attr(attrAgent) }

// DataPerson is the key of a run.finished event with the person who gave the outcome in place of the agent.
const DataPerson = "person"

func reviewingNode(ref core.Ref, _ core.Facts, ev core.Event) core.Ref {
	if node, _ := ev.Data["node"].(string); node != "" && ev.Kind == core.EventRunFinished && ev.Data[DataPerson] == nil {
		ref.Attrs = maps.Clone(ref.Attrs)
		if ref.Attrs == nil {
			ref.Attrs = map[string]string{}
		}
		ref.Attrs[attrNode] = node
	}
	return ref
}
