package trackerkit

import (
	"encoding/json"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// TaskInfo is the typed view of issue-tracker fields stored inside core.TaskFacts.Data.
type TaskInfo struct {
	Body                     string
	State                    string
	Labels                   []string
	Assignee                 string
	Blockers                 []string // refs on this tracker that gate the task
	Children                 []string // refs on this tracker created as children
	BlockersClosed           bool
	ChildrenClosed           bool
	Comments                 []Comment
	LastHumanCommentAfterBot bool
	History                  []StageTransition
}

// SetTaskData writes info into tf.Data so CEL rules and typed callers see the same tracker facts.
func SetTaskData(tf *core.TaskFacts, info TaskInfo) {
	if tf.Data == nil {
		tf.Data = map[string]any{}
	}
	labels := info.Labels
	if labels == nil {
		labels = []string{}
	}
	tf.Data["body"] = info.Body
	tf.Data["state"] = info.State
	tf.Data["labels"] = labels
	tf.Data["assignee"] = info.Assignee
	tf.Data["blockers"] = nonNilStrings(info.Blockers)
	tf.Data["children"] = nonNilStrings(info.Children)
	tf.Data["blockers_closed"] = info.BlockersClosed
	tf.Data["children_closed"] = info.ChildrenClosed
	tf.Data["comments"] = info.Comments
	tf.Data["last_human_comment_after_bot"] = info.LastHumanCommentAfterBot
	tf.Data["history"] = info.History
}

// ReadTaskData extracts a typed TaskInfo view from tf.Data (handling both Go structs and JSON-decoded maps).
func ReadTaskData(tf core.TaskFacts) TaskInfo {
	if tf.Data == nil {
		return TaskInfo{}
	}
	info := TaskInfo{
		Body:     strVal(tf.Data["body"]),
		State:    strVal(tf.Data["state"]),
		Labels:   Labels(tf),
		Assignee: strVal(tf.Data["assignee"]),
		Blockers: StrList(tf.Data["blockers"]),
		Children: StrList(tf.Data["children"]),
		Comments: Comments(tf),
		History:  History(tf),
	}
	info.BlockersClosed, _ = tf.Data["blockers_closed"].(bool)
	info.ChildrenClosed, _ = tf.Data["children_closed"].(bool)
	info.LastHumanCommentAfterBot, _ = tf.Data["last_human_comment_after_bot"].(bool)
	return info
}

func strVal(v any) string {
	s, _ := v.(string)
	return s
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// Labels returns the task's label slice from tf.Data["labels"].
func Labels(tf core.TaskFacts) []string {
	if tf.Data == nil {
		return nil
	}
	return StrList(tf.Data["labels"])
}

// HasLabel reports whether tf carries exact label l.
func HasLabel(tf core.TaskFacts, l string) bool {
	return Has(Labels(tf), l)
}

// State returns the native tracker state from tf.Data["state"].
func State(tf core.TaskFacts) string {
	if tf.Data == nil {
		return ""
	}
	return strVal(tf.Data["state"])
}

// Body returns the task description body from tf.Data["body"].
func Body(tf core.TaskFacts) string {
	if tf.Data == nil {
		return ""
	}
	return strVal(tf.Data["body"])
}

// Assignee returns the task assignee from tf.Data["assignee"].
func Assignee(tf core.TaskFacts) string {
	if tf.Data == nil {
		return ""
	}
	return strVal(tf.Data["assignee"])
}

// Comments extracts typed comments from tf.Data["comments"].
func Comments(tf core.TaskFacts) []Comment {
	if tf.Data == nil || tf.Data["comments"] == nil {
		return nil
	}
	switch v := tf.Data["comments"].(type) {
	case []Comment:
		return v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var out []Comment
		if err := json.Unmarshal(b, &out); err != nil {
			return nil
		}
		return out
	}
}

// NoComment is what LastComment returns for a task without comments.
const NoComment = "-"

// LastComment returns the ID of the last comment of tf.
func LastComment(tf core.TaskFacts) string {
	if all := Comments(tf); len(all) > 0 {
		return all[len(all)-1].ID
	}
	return NoComment
}

// History extracts typed stage transitions from tf.Data["history"].
func History(tf core.TaskFacts) []StageTransition {
	if tf.Data == nil || tf.Data["history"] == nil {
		return nil
	}
	switch v := tf.Data["history"].(type) {
	case []StageTransition:
		return v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		var out []StageTransition
		if err := json.Unmarshal(b, &out); err != nil {
			return nil
		}
		return out
	}
}
