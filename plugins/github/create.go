package github

import (
	"context"
	"fmt"
	"net/http"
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
	body := blockedByBody(spec.Body, spec.BlockedBy)
	if spec.Key != "" {
		marker := trackerkit.TaskKeyMarker(spec.Key)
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
	return core.TaskRef{Tracker: t.name, ID: strconv.Itoa(n)}, nil
}

// FindTask returns the task that CreateTask made with key, if it is among the newest.
func (t *Tracker) FindTask(ctx context.Context, key string) (core.TaskRef, bool, error) {
	return t.findTask(ctx, trackerkit.TaskKeyMarker(key))
}

// findTask looks for marker in the newest issues. It lists them because the search index lags behind
// a create, and a repeated event arrives soon after the first one.
func (t *Tracker) findTask(ctx context.Context, marker string) (core.TaskRef, bool, error) {
	var newest []ghIssue
	if _, err := t.c.Do(ctx, http.MethodGet, t.path("/issues?state=all&sort=created&direction=desc&per_page=100"), nil, &newest); err != nil {
		return core.TaskRef{}, false, err
	}
	for _, is := range newest {
		if is.PullRequest == nil && strings.Contains(is.Body, marker) {
			return core.TaskRef{Tracker: t.name, ID: strconv.Itoa(is.Number)}, true, nil
		}
	}
	return core.TaskRef{}, false, nil
}

// trusted reports whether c comes from an app or from someone with access to the repository.
func (c ghComment) trusted() bool {
	switch c.Association {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	return c.User.Type == "Bot"
}
