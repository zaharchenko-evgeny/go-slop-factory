package youtrack

import (
	"context"
	"errors"
	"net/http"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// applyLinks fills the task's blocker and child refs from the links ReadTask sees: Depend
// INWARD for blockers and Subtask OUTWARD for children, the directions they are created with.
func applyLinks(info *trackerkit.TaskInfo, links []ytLink) {
	for _, l := range links {
		open := false
		var ids []string
		for _, o := range l.Issues {
			open = open || o.Resolved == nil
			ids = append(ids, o.ID)
		}
		switch {
		case l.LinkType.Name == "Subtask" && l.Direction == "OUTWARD":
			info.Children = append(info.Children, ids...)
			info.ChildrenClosed = info.ChildrenClosed && !open
		case l.LinkType.Name == "Depend" && l.Direction == "INWARD":
			info.Blockers = append(info.Blockers, ids...)
			info.BlockersClosed = info.BlockersClosed && !open
		}
	}
}

// command runs a YouTrack command (e.g. "subtask of X") on an issue.
func (t *Tracker) command(ctx context.Context, issueID, query string) error {
	_, err := t.c.Do(ctx, http.MethodPost, "/api/commands", map[string]any{
		"query": query, "issues": []map[string]string{{"idReadable": issueID}},
	}, nil)
	return err
}

func linkedTitles(is ytIssue, linkType, direction string) map[string]bool {
	out := map[string]bool{}
	for _, l := range is.Links {
		if l.LinkType.Name == linkType && l.Direction == direction {
			for _, o := range l.Issues {
				out[o.Summary] = true
			}
		}
	}
	return out
}

func (t *Tracker) createChildren(ctx context.Context, parent string, eff core.Effect) error {
	specs := trackerkit.ChildSpecs(eff.Args)
	if len(specs) == 0 {
		return errors.New("issue.create requires a title or children")
	}
	pi, err := t.issue(ctx, parent)
	if err != nil {
		return err
	}
	existing := linkedTitles(pi, "Subtask", "OUTWARD")
	for _, s := range specs {
		if existing[s.Title] {
			continue
		}
		fields := core.CloneMap(s.Fields)
		if fields == nil {
			fields = map[string]string{}
		}
		for _, name := range t.inherit {
			if v := pi.field(name); v != "" && fields[name] == "" {
				fields[name] = v
			}
		}
		cid, err := t.createIssue(ctx, s.Title, s.Body, fields, s.Labels)
		if err != nil {
			return err
		}
		if err := t.command(ctx, cid, "subtask of "+parent); err != nil {
			return err
		}
	}
	return nil
}

// LinkSubtask implements trackerkit.SubtaskLinker, also between the projects of one YouTrack.
func (t *Tracker) LinkSubtask(ctx context.Context, child string, on core.Tracker, parent string) error {
	p, ok := on.(*Tracker)
	if !ok || p.c.BaseURL != t.c.BaseURL {
		return nil
	}
	if err := t.command(ctx, child, "subtask of "+parent); !trackerkit.Refused(err) {
		return err
	}
	return nil
}

func (t *Tracker) parkBlocker(ctx context.Context, parent string, eff core.Effect) error {
	title := trackerkit.Str(eff.Args["title"])
	if title == "" {
		title = "Blocker for " + parent
	}
	body := trackerkit.Str(eff.Args["body"])
	if body == "" {
		body = trackerkit.Str(eff.Args["reason"])
	}
	pi, err := t.issue(ctx, parent)
	if err != nil {
		return err
	}
	if !linkedTitles(pi, "Depend", "INWARD")[title] {
		bid, err := t.createIssue(ctx, title, body, nil, nil)
		if err != nil {
			return err
		}
		if err := t.command(ctx, bid, "is required for "+parent); err != nil {
			return err
		}
	}
	return t.replaceTag(ctx, pi, trackerkit.BlockedLabel, nil)
}
