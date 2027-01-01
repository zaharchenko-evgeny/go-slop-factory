package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// accessTTL is how long an answer about one person is reused.
const accessTTL = 10 * time.Minute

// access keeps what GitHub said about people: who may change a repository, and who the token belongs to.
type access struct {
	mu       sync.Mutex
	outsider map[string]accessAnswer // by repository and login
	self     string
	selfRead bool
}

type accessAnswer struct {
	outsider bool
	at       time.Time
}

func isMember(association string) bool {
	return slices.Contains([]string{"OWNER", "MEMBER", "COLLABORATOR"}, association)
}

// outsider reports whether the author of a comment or a review has no access to repo. An app has it,
// because someone installed it. GitHub shows a member whose membership is private as a stranger, so the
// permission decides then. A person GitHub says nothing about is an outsider.
func (c *client) outsider(ctx context.Context, repo string, who ghUser, association string) (bool, error) {
	if isMember(association) || strings.EqualFold(who.Type, "Bot") {
		return false, nil
	}
	if who.Login == "" {
		return true, nil
	}
	key := strings.ToLower(repo + " " + who.Login)
	c.access.mu.Lock()
	known, ok := c.access.outsider[key]
	c.access.mu.Unlock()
	if ok && time.Since(known.at) < accessTTL {
		return known.outsider, nil
	}
	var perm struct {
		Role string `json:"role_name"`
		Old  string `json:"permission"`
	}
	_, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/collaborators/%s/permission", repo, url.PathEscape(who.Login)), nil, &perm)
	if err != nil && !refused(err) {
		return false, fmt.Errorf("read the access of %s to %s: %w", who.Login, repo, err)
	}
	// Anyone can read a public repository, so "read" says nothing.
	may := slices.Contains([]string{"admin", "maintain", "write", "triage"}, perm.Role) || perm.Old == "admin" || perm.Old == "write"
	c.access.mu.Lock()
	defer c.access.mu.Unlock()
	if c.access.outsider == nil {
		c.access.outsider = map[string]accessAnswer{}
	}
	c.access.outsider[key] = accessAnswer{outsider: !may, at: time.Now()}
	return !may, nil
}

// own reports whether the token of the factory wrote something as who. Only then is a factory marker in it
// true: anyone can write the same text. The token of an app has no user, and its comments come from a bot.
func (c *client) own(ctx context.Context, who ghUser) (bool, error) {
	if strings.EqualFold(who.Type, "Bot") {
		return true, nil
	}
	c.access.mu.Lock()
	self, known := c.access.self, c.access.selfRead
	c.access.mu.Unlock()
	if !known {
		var me ghUser
		if _, err := c.Do(ctx, http.MethodGet, "/user", nil, &me); err != nil && !refused(err) {
			return false, fmt.Errorf("read the user of the token: %w", err)
		}
		self = me.Login
		c.access.mu.Lock()
		c.access.self, c.access.selfRead = self, true
		c.access.mu.Unlock()
	}
	return self != "" && strings.EqualFold(self, who.Login), nil
}

// refused reports an answer that the token may not know, not a failure of the service.
func refused(err error) bool {
	var he *trackerkit.HTTPError
	return errors.As(err, &he) && slices.Contains([]int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound}, he.Status)
}
