package trackerkit

import (
	"errors"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// ChildIssueSpec describes a split child or follow-up ticket to create.
type ChildIssueSpec struct {
	Title  string            `json:"title" yaml:"title"`
	Body   string            `json:"body" yaml:"body"`
	Repo   string            `json:"repo,omitempty" yaml:"repo,omitempty"`
	Labels []string          `json:"labels,omitempty" yaml:"labels,omitempty"`
	Fields map[string]string `json:"fields,omitempty" yaml:"fields,omitempty"`
	// After lists the titles of earlier children that must close before this one proceeds.
	After []string `json:"after,omitempty" yaml:"after,omitempty"`
	// Stage is where every child starts. It comes from the workflow, not from the child.
	Stage string `json:"stage,omitempty" yaml:"stage,omitempty"`
}

// ChildSpecs reads the children of issue.create: args.children, a list in delivery order, or the single
// issue in args itself. It refuses the whole list when one child cannot be created as it is meant.
func ChildSpecs(args map[string]any) ([]ChildIssueSpec, error) {
	items := []any{args}
	if list, ok := args["children"]; ok && list != nil {
		if items, ok = list.([]any); !ok || len(items) == 0 {
			return nil, errors.New("issue.create: children must be a list with at least one child")
		}
	}
	out := make([]ChildIssueSpec, 0, len(items))
	titles := map[string]bool{}
	for i, item := range items {
		m, _ := item.(map[string]any)
		s := ChildIssueSpec{Title: Str(m["title"]), Body: NoMarkers(Str(m["body"])), Repo: Str(m["repo"]), Labels: StrList(m["labels"]), After: StrList(m["after"]), Stage: Str(args["stage"])}
		if s.Title == "" {
			return nil, fmt.Errorf("issue.create: child %d has no title", i+1)
		}
		if titles[s.Title] {
			return nil, fmt.Errorf("issue.create: two children have the title %q", s.Title)
		}
		for _, title := range s.After {
			if !titles[title] {
				return nil, fmt.Errorf("issue.create: child %q comes after %q, which is no earlier child", s.Title, title)
			}
		}
		var err error
		if s.Fields, err = fieldsArg(m["fields"]); err != nil {
			return nil, err
		}
		titles[s.Title] = true
		out = append(out, s)
	}
	return out, nil
}

// Task returns the task to create for the child. ids holds the IDs of its siblings by title.
func (s ChildIssueSpec) Task(ids map[string]string) core.NewTaskSpec {
	spec := core.NewTaskSpec{Title: s.Title, Body: s.Body, Stage: s.Stage, Labels: s.Labels, Fields: core.CloneMap(s.Fields)}
	if spec.Fields == nil {
		spec.Fields = map[string]string{}
	}
	for _, title := range s.After {
		spec.BlockedBy = append(spec.BlockedBy, ids[title])
	}
	return spec
}
