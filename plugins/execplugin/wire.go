package execplugin

import (
	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// wireTaskFacts is the tracker.read_task reply: core facts plus the flat legacy fields an
// external plugin may still return.
type wireTaskFacts struct {
	core.TaskFacts
	Body                     string                       `json:"body,omitempty"`
	State                    string                       `json:"state,omitempty"`
	Labels                   []string                     `json:"labels,omitempty"`
	Assignee                 string                       `json:"assignee,omitempty"`
	Blockers                 []string                     `json:"blockers,omitempty"`
	Children                 []string                     `json:"children,omitempty"`
	BlockersClosed           *bool                        `json:"blockers_closed,omitempty"`
	ChildrenClosed           *bool                        `json:"children_closed,omitempty"`
	Comments                 []trackerkit.Comment         `json:"comments,omitempty"`
	LastHumanCommentAfterBot *bool                        `json:"last_human_comment_after_bot,omitempty"`
	History                  []trackerkit.StageTransition `json:"history,omitempty"`
}
