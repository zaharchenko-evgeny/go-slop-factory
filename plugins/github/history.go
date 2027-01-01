package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

type ghIssueEvent struct {
	Event     string    `json:"event"`
	Label     ghLabel   `json:"label"`
	Actor     ghUser    `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
}

// loadStageHistory reads the stage labels people and the factory added, so that timers and stage
// timeouts work. GitHub lists an event some time after the label: until then the time is unknown, and
// no timer fires. StageAttempts stays with the journal, which has no such delay.
func (t *Tracker) loadStageHistory(ctx context.Context, f *core.TaskFacts, info *trackerkit.TaskInfo) error {
	if f.Stage == "" {
		return nil
	}
	events, err := getAll[ghIssueEvent](ctx, t.c, t.path("/issues/%s/events", url.PathEscape(f.ID)))
	var he *trackerkit.HTTPError
	if errors.As(err, &he) && he.Status == http.StatusNotFound {
		return nil // a GitHub-compatible server without issue events
	}
	if err != nil {
		return fmt.Errorf("read the stage history of %s: %w", f.ID, err)
	}
	for _, e := range events {
		if e.Event != "labeled" {
			continue
		}
		if st, ok := t.stages.Parse(t.prefix, e.Label.Name); ok {
			info.History = append(info.History, trackerkit.StageTransition{Stage: st, At: e.CreatedAt, By: e.Actor.Login})
		}
	}
	if n := len(info.History); n > 0 && info.History[n-1].Stage == f.Stage {
		f.StageSince = info.History[n-1].At
	}
	return nil
}

func (t *Tracker) comments(ctx context.Context, id, since string) ([]ghComment, error) {
	p := t.path("/issues/%s/comments", url.PathEscape(id))
	if since != "" {
		p += "?since=" + url.QueryEscape(since)
	}
	return getAll[ghComment](ctx, t.c, p)
}

func (t *Tracker) coreComment(c ghComment) trackerkit.Comment {
	cc := trackerkit.Comment{ID: strconv.FormatInt(c.ID, 10), Author: c.User.Login, Body: c.Body, CreatedAt: c.CreatedAt,
		IsBot: c.User.Type == "Bot" || isFactoryBody(c.Body), Trusted: c.trusted()}
	if m := slotRe.FindStringSubmatch(c.Body); m != nil {
		cc.Slot = m[1]
	}
	return cc
}

// fieldsFromLabels maps "k:v" labels (other than stage labels) to fields.
