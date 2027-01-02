package github

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// CommentAsPerson comments with the token of reply_token_env. Without that key it uses the token of the
// factory, which is right when the factory works with the account of its owner.
func (t *Tracker) CommentAsPerson(ctx context.Context, ref core.TaskRef, body string) (trackerkit.Comment, error) {
	if err := trackerkit.CheckPersonComment(body); err != nil {
		return trackerkit.Comment{}, err
	}
	env := cmp.Or(t.cfg.ReplyTokenEnv, t.cfg.TokenEnv)
	c, err := newClient(t.cfg.URL, defaultURL, env, t.cfg.Extra)
	if err != nil {
		return trackerkit.Comment{}, err
	}
	c.useGHCLI = false // a checkout may have the token of an app
	if c.Token == "" {
		return trackerkit.Comment{}, fmt.Errorf("no GitHub token of a person: export %s or run `gh auth login`", cmp.Or(env, "the variable of reply_token_env"))
	}
	var me ghUser
	if _, err := c.Do(ctx, http.MethodGet, "/user", nil, &me); err != nil && !refused(err) {
		return trackerkit.Comment{}, fmt.Errorf("read the user of the token: %w", err)
	}
	if me.Type != "User" {
		return trackerkit.Comment{}, errors.New("the GitHub token belongs to an app or is not valid, and only a person can answer: put your own token into the variable of trackers." + t.name + ".reply_token_env")
	}
	var made ghComment
	if _, err := c.Do(ctx, http.MethodPost, t.path("/issues/%s/comments", url.PathEscape(ref.ID)), map[string]string{"body": body}, &made); err != nil {
		return trackerkit.Comment{}, err
	}
	return trackerkit.Comment{ID: strconv.FormatInt(made.ID, 10), Author: cmp.Or(made.User.Login, me.Login), Body: body, CreatedAt: made.CreatedAt}, nil
}
