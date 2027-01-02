package youtrack

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/url"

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
	c := trackerkit.NewClient(t.cfg.URL, "", env)
	if c.Token == "" {
		return trackerkit.Comment{}, fmt.Errorf("no YouTrack token of a person: export %s", cmp.Or(env, "the variable of reply_token_env"))
	}
	var me struct {
		Login string `json:"login"`
	}
	if _, err := c.Do(ctx, http.MethodGet, "/api/users/me?fields=login", nil, &me); err != nil {
		return trackerkit.Comment{}, fmt.Errorf("read the user of the token: %w", err)
	}
	if t.botLogin != "" && me.Login == t.botLogin {
		return trackerkit.Comment{}, fmt.Errorf("the YouTrack token belongs to the account %s of the factory, and only a person can answer: put your own token into the variable of trackers.%s.reply_token_env", me.Login, t.name)
	}
	var made ytComment
	if _, err := c.Do(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(ref.ID)+"/comments?fields=id,created,author(login)", map[string]string{"text": body}, &made); err != nil {
		return trackerkit.Comment{}, err
	}
	return trackerkit.Comment{ID: made.ID, Author: cmp.Or(made.Author.Login, me.Login), Body: body, CreatedAt: ms(made.Created)}, nil
}
