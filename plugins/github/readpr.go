package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// ReadPR reads live PR facts, reusing a short-lived snapshot when one exists.
// A nil result is cached too, so a task without a PR costs one list request per TTL.
func (v *VCS) ReadPR(ctx context.Context, repo core.RepoSpec, branch string) (*vcs.PRFacts, error) {
	r, err := slug(repo)
	if err != nil {
		return nil, err
	}
	key := r + "\x00" + branch
	if v.c != nil && v.c.cache != nil {
		if facts, ok := v.c.cache.getSnapshot(key); ok {
			return facts, nil
		}
	}
	facts, err := v.readPR(ctx, r, branch)
	if err != nil {
		return nil, err
	}
	if v.c != nil && v.c.cache != nil {
		v.c.cache.putSnapshot(key, facts)
	}
	return facts, nil
}

func (v *VCS) readPR(ctx context.Context, r, branch string) (*vcs.PRFacts, error) {
	pr, err := v.findPR(ctx, r, branch)
	if err != nil || pr == nil {
		return nil, err
	}
	f := &vcs.PRFacts{
		Number: pr.Number, Repo: r, Branch: branch, Head: pr.Head.SHA, Base: pr.Base.Ref,
		Author: pr.User.Login, URL: pr.HTMLURL, Merged: pr.MergedAt != nil, CI: "none",
		Conflicting: (pr.Mergeable != nil && !*pr.Mergeable) || pr.MergeableState == "dirty",
		Behind:      pr.MergeableState == "behind",
	}
	if f.Reviews, err = v.reviews(ctx, r, pr.Number); err != nil {
		return nil, err
	}
	summarizeReviews(f)
	f.UnresolvedThreads = v.unresolvedThreadCount(ctx, r, pr.Number)
	if f.CI, err = v.ciState(ctx, r, f.Head); err != nil {
		return nil, err
	}
	files, err := getAll[struct {
		Filename string `json:"filename"`
	}](ctx, v.c, fmt.Sprintf("/repos/%s/pulls/%d/files", r, pr.Number))
	if err != nil {
		return nil, err
	}
	for _, fl := range files {
		if !strings.HasPrefix(fl.Filename, ".factory/") {
			f.ProductChanged = true
			break
		}
	}
	return f, nil
}

func (v *VCS) reviews(ctx context.Context, repo string, n int) ([]vcs.Review, error) {
	rs, err := getAll[ghReview](ctx, v.c, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, n))
	if err != nil {
		return nil, err
	}
	out := make([]vcs.Review, 0, len(rs))
	for _, r := range rs {
		if r.State == "PENDING" || r.State == "DISMISSED" {
			continue
		}
		out = append(out, r.toCore())
	}
	return out, nil
}

func newCIClient(cfg vcs.Config) (*client, error) {
	ciEnv := trackerkit.Str(cfg.Extra["ci_token_env"])
	if ciEnv == "" {
		return nil, nil
	}
	if tok := strings.TrimSpace(os.Getenv(ciEnv)); tok == "" || tok == "unset" {
		return nil, nil
	}
	return newClient(cfg.URL, defaultURL, ciEnv, cfg.Extra)
}

func isForbidden(err error) bool {
	var he *trackerkit.HTTPError
	return errors.As(err, &he) && he.Status == http.StatusForbidden
}

// ciState folds check runs and commit statuses into green/red/pending/none.
// HTTP 403 (for example a GitHub App token without checks:read or statuses:read) degrades to
// "pending" so a known failure still reports "red" and unreadable CI is never falsely "green".
func (v *VCS) ciState(ctx context.Context, repo, sha string) (string, error) {
	var runs struct {
		CheckRuns []struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"check_runs"`
	}
	c := v.c
	if v.ciClient != nil {
		c = v.ciClient
	}
	unreadable := false
	if _, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=%d", repo, sha, perPage), nil, &runs); err != nil {
		if v.ciClient != nil || !isForbidden(err) {
			return "", err
		}
		unreadable = true
	}
	var status struct {
		TotalCount int    `json:"total_count"`
		State      string `json:"state"`
	}
	if _, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s/status", repo, sha), nil, &status); err != nil {
		if v.ciClient != nil || !isForbidden(err) {
			return "", err
		}
		unreadable = true
	}
	red, pending, seen := false, false, false
	for _, r := range runs.CheckRuns {
		seen = true
		if r.Status != "completed" {
			pending = true
			continue
		}
		switch r.Conclusion {
		case "success", "neutral", "skipped":
		default:
			red = true
		}
	}
	if status.TotalCount > 0 {
		seen = true
		switch status.State {
		case "failure", "error":
			red = true
		case "pending":
			pending = true
		}
	}
	switch {
	case red:
		return "red", nil
	case pending || unreadable:
		return "pending", nil
	case seen:
		return "green", nil
	}
	return "none", nil
}
