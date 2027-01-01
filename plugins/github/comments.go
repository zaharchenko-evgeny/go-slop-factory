package github

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func (t *Tracker) comments(ctx context.Context, id string) ([]ghComment, error) {
	return getAll[ghComment](ctx, t.c, t.path("/issues/%s/comments", url.PathEscape(id)))
}

func (t *Tracker) coreComment(ctx context.Context, c ghComment) (trackerkit.Comment, error) {
	outsider, err := t.c.outsider(ctx, t.repo, c.User, c.Association)
	if err != nil {
		return trackerkit.Comment{}, err
	}
	cc := trackerkit.Comment{ID: strconv.FormatInt(c.ID, 10), Author: c.User.Login, Body: c.Body, CreatedAt: c.CreatedAt,
		IsBot: c.User.Type == "Bot" || isFactoryBody(c.Body), Trusted: !outsider, Outsider: outsider}
	if m := slotRe.FindStringSubmatch(c.Body); m != nil {
		cc.Slot = m[1]
	}
	return cc, nil
}

func (t *Tracker) postComment(ctx context.Context, id, body string) error {
	_, err := t.c.Do(ctx, http.MethodPost, t.path("/issues/%s/comments", url.PathEscape(id)), map[string]string{"body": body}, nil)
	return err
}

func (t *Tracker) upsertComment(ctx context.Context, id, slot, body string) error {
	if slot == "" {
		return errors.New("comment.upsert requires a slot")
	}
	full := body + "\n\n" + slotMarker(slot)
	cs, err := t.comments(ctx, id)
	if err != nil {
		return err
	}
	for _, c := range cs {
		if !strings.Contains(c.Body, slotMarker(slot)) {
			continue
		}
		outsider, err := t.c.outsider(ctx, t.repo, c.User, c.Association)
		if err != nil {
			return err
		}
		if !outsider {
			if c.Body == full {
				return nil
			}
			_, err := t.c.Do(ctx, http.MethodPatch, t.path("/issues/comments/%d", c.ID), map[string]string{"body": full}, nil)
			return err
		}
	}
	return t.postComment(ctx, id, full)
}
