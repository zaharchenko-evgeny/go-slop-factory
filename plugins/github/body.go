package github

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// blockedByBody appends one "Blocked by #N" line per blocker, the form blockedByRe reads back.
func blockedByBody(body string, blockedBy []string) string {
	for _, ref := range blockedBy {
		if ref = strings.TrimPrefix(strings.TrimSpace(ref), "#"); ref == "" {
			continue
		}
		body = strings.TrimRight(body, "\n")
		if body != "" {
			body += "\n\n"
		}
		body += "Blocked by #" + ref
	}
	return body
}

// appendBody adds line to the parent issue body unless present.
func (t *Tracker) appendBody(ctx context.Context, id, line string) error {
	is, err := t.issue(ctx, id)
	if err != nil {
		return err
	}
	if strings.Contains(is.Body, line) {
		return nil
	}
	body := strings.TrimRight(is.Body, "\n")
	if body != "" {
		body += "\n\n"
	}
	return t.patch(ctx, id, map[string]any{"body": body + line})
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
	existingTitles := map[string]bool{}
	for _, m := range childRe.FindAllStringSubmatch(pi.Body, -1) {
		if ch, err := t.issue(ctx, m[2]); err == nil && ch.Title != "" {
			existingTitles[ch.Title] = true
		}
	}
	for _, s := range specs {
		if s.Title != "" && existingTitles[s.Title] {
			continue
		}
		labels := append([]string(nil), s.Labels...)
		for k, v := range s.Fields {
			labels = append(labels, k+":"+v)
		}
		for k, v := range t.fieldsFromLabels(pi.labelNames()) { // inherit scope
			if _, ok := s.Fields[k]; !ok {
				labels = append(labels, k+":"+v)
			}
		}
		body := strings.TrimRight(s.Body, "\n") + "\n\nParent: #" + parent
		n, err := t.createIssue(ctx, s.Title, strings.TrimLeft(body, "\n"), labels)
		if err != nil {
			return err
		}
		if s.Title != "" {
			existingTitles[s.Title] = true
		}
		if err := t.appendBody(ctx, parent, fmt.Sprintf("- [ ] #%d", n)); err != nil {
			return err
		}
	}
	return nil
}

func (t *Tracker) parkBlocker(ctx context.Context, parent string, eff core.Effect) error {
	title := trackerkit.Str(eff.Args["title"])
	if title == "" {
		title = "Blocker for #" + parent
	}
	body := trackerkit.Str(eff.Args["body"])
	if body == "" {
		body = trackerkit.Str(eff.Args["reason"])
	}
	pi, err := t.issue(ctx, parent)
	if err != nil {
		return err
	}
	if !blockedByRe.MatchString(pi.Body) || !t.hasBlockerTitled(ctx, pi.Body, title) {
		n, err := t.createIssue(ctx, title, strings.TrimSpace(body+"\n\nBlocks #"+parent), nil)
		if err != nil {
			return err
		}
		if err := t.appendBody(ctx, parent, fmt.Sprintf("Blocked by #%d", n)); err != nil {
			return err
		}
	}
	return t.replaceLabel(ctx, parent, trackerkit.BlockedLabel)
}
