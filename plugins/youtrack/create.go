package youtrack

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func (t *Tracker) CreateTask(ctx context.Context, spec core.NewTaskSpec) (core.TaskRef, error) {
	if spec.Title == "" {
		return core.TaskRef{}, fmt.Errorf("tracker %s: create task requires a title", t.name)
	}
	body, marker := spec.Body, ""
	if spec.Key != "" {
		marker = trackerkit.TaskKeyMarker(spec.Key)
		if ref, found, err := t.findTask(ctx, marker); err != nil || found {
			return ref, err
		}
		body += "\n\n" + marker
	}
	fields := core.CloneMap(spec.Fields)
	if fields == nil {
		fields = map[string]string{}
	}
	labels := append([]string(nil), spec.Labels...)
	if spec.Stage != "" {
		labels = append(labels, t.prefix+spec.Stage)
		state := t.cfg.StateMirror[spec.Stage]
		if state == "" && spec.Stage == "done" {
			state = t.cfg.DoneState
		}
		if state != "" {
			fields["State"] = state
		}
	}
	id, err := t.createIssue(ctx, spec.Title, body, fields, labels)
	if err != nil {
		return core.TaskRef{}, err
	}
	for _, blocker := range spec.BlockedBy {
		blocker = strings.TrimPrefix(strings.TrimSpace(blocker), "#")
		if blocker == "" {
			continue
		}
		// "is required for" on the blocker is the Depend INWARD link ReadTask counts as a blocker.
		if err := t.command(ctx, blocker, "is required for "+id); err != nil {
			return core.TaskRef{}, fmt.Errorf("tracker %s: link blocker %s: %w", t.name, blocker, err)
		}
	}
	ref := core.TaskRef{Tracker: t.name, ID: id}
	if marker == "" {
		return ref, nil
	}
	// A create that a crashed process sent may have arrived since the look above. The oldest issue wins.
	if first, found, err := t.findTask(ctx, marker); err != nil || found {
		return first, err
	}
	return ref, nil
}

// FindTask returns the task that CreateTask made with key, if it is among the newest.
func (t *Tracker) FindTask(ctx context.Context, key string) (core.TaskRef, bool, error) {
	return t.findTask(ctx, trackerkit.TaskKeyMarker(key))
}

// findTask returns the oldest of the newest issues of the project that hold marker, so every caller gets the
// same one when a crash made two.
func (t *Tracker) findTask(ctx context.Context, marker string) (core.TaskRef, bool, error) {
	var newest []ytIssue
	p := fmt.Sprintf("/api/issues?query=%s&fields=%s&$top=100", url.QueryEscape(t.query(nil, false)+" sort by: created desc"), url.QueryEscape("idReadable,description"))
	if _, err := t.c.Do(ctx, http.MethodGet, p, nil, &newest); err != nil {
		return core.TaskRef{}, false, err
	}
	for _, is := range slices.Backward(newest) {
		if strings.Contains(is.Description, marker) {
			return core.TaskRef{Tracker: t.name, ID: is.ID}, true, nil
		}
	}
	return core.TaskRef{}, false, nil
}

// self returns the login of the token, which is the author of every comment the factory writes.
func (t *Tracker) self(ctx context.Context) (string, error) {
	t.selfMu.Lock()
	defer t.selfMu.Unlock()
	if t.selfLogin == "" {
		var me struct {
			Login string `json:"login"`
		}
		if _, err := t.c.Do(ctx, http.MethodGet, "/api/users/me?fields=login", nil, &me); err != nil {
			return "", fmt.Errorf("tracker %s: read the token's user: %w", t.name, err)
		}
		t.selfLogin = me.Login
	}
	return t.selfLogin, nil
}

// markTrusted marks the comments the factory itself wrote. Only a comment with a factory marker needs it.
func (t *Tracker) markTrusted(ctx context.Context, cs []trackerkit.Comment) error {
	for i := range cs {
		if !strings.Contains(cs[i].Body, factoryMark) {
			continue
		}
		self, err := t.self(ctx)
		if err != nil {
			return err
		}
		cs[i].Trusted = self != "" && cs[i].Author == self
	}
	return nil
}
