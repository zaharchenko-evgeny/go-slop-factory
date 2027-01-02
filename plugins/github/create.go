package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// CreateTask opens a standalone issue; stage and fields become labels, as ReadTask reads them back.
func (t *Tracker) CreateTask(ctx context.Context, spec core.NewTaskSpec) (core.TaskRef, error) {
	if spec.Title == "" {
		return core.TaskRef{}, fmt.Errorf("tracker %s: create task requires a title", t.name)
	}
	body, marker := blockedByBody(spec.Body, spec.BlockedBy), ""
	if spec.Key != "" {
		marker = trackerkit.TaskKeyMarker(spec.Key)
		if ref, found, err := t.findTask(ctx, marker); err != nil || found {
			return ref, err
		}
		body += "\n\n" + marker
	}
	labels := append([]string(nil), spec.Labels...)
	if spec.Stage != "" {
		labels = append(labels, t.prefix+spec.Stage)
	}
	var fieldLabels []string
	for k, v := range spec.Fields {
		fieldLabels = append(fieldLabels, k+":"+v)
	}
	sort.Strings(fieldLabels)
	n, err := t.createIssue(ctx, spec.Title, body, append(labels, fieldLabels...))
	if err != nil {
		return core.TaskRef{}, err
	}
	ref := core.TaskRef{Tracker: t.name, ID: strconv.Itoa(n)}
	if marker == "" {
		return ref, nil
	}
	// A create that a crashed process sent may have arrived since the look above. The oldest issue wins.
	first, found, err := t.findTask(ctx, marker)
	if err != nil || !found || first == ref {
		return ref, err
	}
	return first, t.patch(ctx, ref.ID, map[string]any{"state": "closed", "state_reason": "not_planned"})
}

// FindTask returns the task that CreateTask made with key, if it is among the newest.
func (t *Tracker) FindTask(ctx context.Context, key string) (core.TaskRef, bool, error) {
	return t.findTask(ctx, trackerkit.TaskKeyMarker(key))
}

// findTask returns the oldest of the newest issues that hold marker. It lists them because the search index lags behind
// a create, and a repeated event arrives soon after the first one.
func (t *Tracker) findTask(ctx context.Context, marker string) (core.TaskRef, bool, error) {
	var newest []ghIssue
	if _, err := t.c.Do(ctx, http.MethodGet, t.path("/issues?state=all&sort=created&direction=desc&per_page=100"), nil, &newest); err != nil {
		return core.TaskRef{}, false, err
	}
	first := 0
	for _, is := range newest {
		if is.PullRequest == nil && strings.Contains(is.Body, marker) && (first == 0 || is.Number < first) {
			first = is.Number
		}
	}
	return core.TaskRef{Tracker: t.name, ID: strconv.Itoa(first)}, first != 0, nil
}

// LinkSubtask implements trackerkit.SubtaskLinker with a sub-issue. GitHub allows that between the
// repositories of one owner, and refuses an issue that has a parent already.
func (t *Tracker) LinkSubtask(ctx context.Context, child string, on core.Tracker, parent string) error {
	p, ok := on.(*Tracker)
	if !ok || p.c.BaseURL != t.c.BaseURL {
		return nil
	}
	is, err := t.issue(ctx, child)
	if err != nil {
		return err
	}
	_, err = p.c.Do(ctx, http.MethodPost, p.path("/issues/%s/sub_issues", url.PathEscape(parent)), map[string]any{"sub_issue_id": is.ID}, nil)
	if trackerkit.Refused(err) {
		return nil
	}
	return err
}
