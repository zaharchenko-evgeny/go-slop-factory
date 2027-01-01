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
	assignees := make([]string, 0, len(pr.Assignees))
	for _, a := range pr.Assignees {
		if a.Login != "" {
			assignees = append(assignees, a.Login)
		}
	}
	f := &vcs.PRFacts{
		Number: pr.Number, Repo: r, Branch: branch, Head: pr.Head.SHA, Base: pr.Base.Ref,
		Author: pr.User.Login, Assignees: assignees, URL: pr.HTMLURL, Merged: pr.MergedAt != nil, CI: "none",
		Conflicting: (pr.Mergeable != nil && !*pr.Mergeable) || pr.MergeableState == "dirty",
		Behind:      pr.MergeableState == "behind",
		Settling:    pr.Mergeable == nil && pr.MergedAt == nil && pr.State == "open",
	}
	if f.Reviews, err = v.reviews(ctx, r, pr.Number); err != nil {
		return nil, err
	}
	summarizeReviews(f)
	if f.UnresolvedThreads, err = v.unresolvedThreadCount(ctx, r, pr.Number); err != nil {
		return nil, err
	}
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
		rv, err := v.coreReview(ctx, repo, r)
		if err != nil {
			return nil, err
		}
		out = append(out, rv)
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

type ciRun struct {
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// ciRuns reads check runs for sha, falling back to Actions workflow runs on HTTP 403 because
// GitHub fine-grained PATs cannot call /check-runs and use Actions: Read-only instead.
func (v *VCS) ciRuns(ctx context.Context, c *client, repo, sha string) ([]ciRun, bool, error) {
	var runs struct {
		CheckRuns []ciRun `json:"check_runs"`
	}
	_, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=%d", repo, sha, perPage), nil, &runs)
	if err == nil {
		return runs.CheckRuns, false, nil
	}
	if !isForbidden(err) {
		return nil, false, err
	}
	var wf struct {
		WorkflowRuns []ciRun `json:"workflow_runs"`
	}
	if _, aerr := c.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/runs?head_sha=%s&per_page=%d", repo, sha, perPage), nil, &wf); aerr == nil {
		return wf.WorkflowRuns, false, nil
	} else if v.ciClient != nil || !isForbidden(aerr) {
		return nil, false, aerr
	}
	return nil, true, nil
}

// ciState folds check runs (or Actions workflow runs) and commit statuses into green/red/pending/none.
// HTTP 403 on the default token degrades to "pending" so unreadable CI is never falsely "green";
// an explicit ci_token_env surfaces its 403 so missing permissions are caught immediately.
func (v *VCS) ciState(ctx context.Context, repo, sha string) (string, error) {
	c := v.c
	if v.ciClient != nil {
		c = v.ciClient
	}
	runs, unreadable, err := v.ciRuns(ctx, c, repo, sha)
	if err != nil {
		return "", err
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
	for _, r := range runs {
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

func parseUserMap(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok || len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s := strings.TrimSpace(trackerkit.Str(v)); s != "" {
			out[strings.ToLower(strings.TrimSpace(k))] = s
		}
	}
	return out
}

func (v *VCS) assign(ctx context.Context, repo string, pr *ghPR, eff core.Effect) error {
	names := trackerkit.StrList(eff.Args["assignees"])
	if len(names) == 0 {
		names = trackerkit.StrList(eff.Args["value"])
	}
	if len(names) == 0 {
		return errors.New("pr.assign requires assignees")
	}
	have := make(map[string]bool, len(pr.Assignees))
	for _, a := range pr.Assignees {
		have[strings.ToLower(a.Login)] = true
	}
	var add []string
	for _, n := range names {
		if mapped, ok := v.userMap[strings.ToLower(n)]; ok {
			n = mapped
		}
		if n != "" && !have[strings.ToLower(n)] {
			have[strings.ToLower(n)] = true
			add = append(add, n)
		}
	}
	if len(add) == 0 {
		return nil
	}
	_, err := v.c.Do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/issues/%d/assignees", repo, pr.Number),
		map[string]any{"assignees": add}, nil)
	return err
}
