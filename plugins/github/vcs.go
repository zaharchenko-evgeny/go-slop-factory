// Package github is a VCS adapter over the GitHub pull request REST API plus
// real `git push` for PushBranch.
package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// VCS implements core.VCS over GitHub.
type VCS struct {
	name        string
	c           *trackerkit.Client
	labelPrefix string
}

// NewVCS builds the adapter. cfg.Extra["label_prefix"] (default "stage:") is used by pr.mirror_stage.
func NewVCS(name string, cfg vcs.Config) (*VCS, error) {
	c := trackerkit.NewClient(cfg.URL, defaultURL, cfg.TokenEnv)
	c.Accept = "application/vnd.github+json"
	prefix := trackerkit.Str(cfg.Extra["label_prefix"])
	if prefix == "" {
		prefix = "stage:"
	}
	return &VCS{name: name, c: c, labelPrefix: prefix}, nil
}

func (v *VCS) Name() string { return v.name }

var urlSlugRe = regexp.MustCompile(`[:/]([^/:]+/[^/]+?)(?:\.git)?/?$`)

// slug derives "owner/name" from a RepoSpec.
func slug(r core.RepoSpec) (string, error) {
	if strings.Count(r.Name, "/") == 1 {
		return r.Name, nil
	}
	if m := urlSlugRe.FindStringSubmatch(r.URL); m != nil {
		return m[1], nil
	}
	return "", fmt.Errorf("cannot derive owner/name from repo %q (%s)", r.Name, r.URL)
}

type ghPR struct {
	Number         int        `json:"number"`
	HTMLURL        string     `json:"html_url"`
	State          string     `json:"state"`
	MergedAt       *time.Time `json:"merged_at"`
	Mergeable      *bool      `json:"mergeable"`
	MergeableState string     `json:"mergeable_state"`
	User           struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

type ghReview struct {
	ID     int64  `json:"id"`
	Body   string `json:"body"`
	State  string `json:"state"`
	Commit string `json:"commit_id"`
	User   struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	SubmittedAt time.Time `json:"submitted_at"`
}

var reviewRe = regexp.MustCompile(`<!-- factory:review focus=(\S*) head=(\S+) verdict=(\S+) -->`)

func marker(focus, head, verdict string) string {
	return fmt.Sprintf("<!-- factory:review focus=%s head=%s verdict=%s -->", focus, head, verdict)
}

// findPR returns the open PR for branch, else the most recent one, else nil.
func (v *VCS) findPR(ctx context.Context, repo, branch string) (*ghPR, error) {
	owner, _, _ := strings.Cut(repo, "/")
	q := url.Values{"head": {owner + ":" + branch}, "state": {"all"}}
	prs, err := getAll[ghPR](ctx, v.c, "/repos/"+repo+"/pulls?"+q.Encode())
	if err != nil {
		return nil, err
	}
	var best *ghPR
	for i := range prs {
		p := &prs[i]
		if p.State == "open" {
			return v.full(ctx, repo, p)
		}
		if best == nil || p.Number > best.Number {
			best = p
		}
	}
	if best == nil {
		return nil, nil
	}
	return v.full(ctx, repo, best)
}

// full re-reads a PR (the list endpoint omits mergeability).
func (v *VCS) full(ctx context.Context, repo string, p *ghPR) (*ghPR, error) {
	var out ghPR
	if _, err := v.c.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, p.Number), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (r ghReview) toCore() vcs.Review {
	rv := vcs.Review{ID: fmt.Sprint(r.ID), Author: r.User.Login, Body: r.Body, Head: r.Commit, CreatedAt: r.SubmittedAt,
		IsBot: r.User.Type == "Bot"}
	switch r.State {
	case "APPROVED":
		rv.Verdict = "approve"
	case "CHANGES_REQUESTED":
		rv.Verdict = "request_changes"
	default:
		rv.Verdict = "comment"
	}
	if m := reviewRe.FindStringSubmatch(r.Body); m != nil {
		rv.Focus, rv.Head, rv.Verdict, rv.IsBot = m[1], m[2], m[3], true
	}
	return rv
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

// ciState folds check runs and commit statuses into green/red/pending/none.
func (v *VCS) ciState(ctx context.Context, repo, sha string) (string, error) {
	var runs struct {
		CheckRuns []struct {
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"check_runs"`
	}
	if _, err := v.c.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s/check-runs?per_page=%d", repo, sha, perPage), nil, &runs); err != nil {
		return "", err
	}
	var status struct {
		TotalCount int    `json:"total_count"`
		State      string `json:"state"`
	}
	if _, err := v.c.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/commits/%s/status", repo, sha), nil, &status); err != nil {
		return "", err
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
	case pending:
		return "pending", nil
	case seen:
		return "green", nil
	}
	return "none", nil
}

func (v *VCS) ReadPR(ctx context.Context, repo core.RepoSpec, branch string) (*vcs.PRFacts, error) {
	r, err := slug(repo)
	if err != nil {
		return nil, err
	}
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

func (v *VCS) PushBranch(ctx context.Context, worktree, branch string) (string, error) {
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = worktree
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := run("push", "origin", branch); err != nil {
		return "", err
	}
	sha, err := run("rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return run("rev-parse", "HEAD")
	}
	return sha, nil
}

func str(x any) string { return trackerkit.Str(x) }

func (v *VCS) Apply(ctx context.Context, eff core.Effect) error {
	repo, branch := vcs.TargetRepo(eff), vcs.TargetBranch(eff)
	if strings.Count(repo, "/") != 1 {
		if resolved, err := slug(core.RepoSpec{Name: repo, URL: eff.Target.Attr("repo_url")}); err == nil {
			repo = resolved
		}
	}
	if strings.Count(repo, "/") != 1 {
		return fmt.Errorf("effect %s: target repo %q must be owner/name", eff.Kind, repo)
	}
	if branch == "" {
		return fmt.Errorf("effect %s has no target branch", eff.Kind)
	}
	if eff.Kind == vcs.EffectPROpen {
		return v.open(ctx, repo, branch, eff)
	}
	switch eff.Kind {
	case vcs.EffectReviewPut, vcs.EffectPRRequestReviewers, vcs.EffectPRResolveThreads, vcs.EffectPRMirrorStage, vcs.EffectBranchUpdate, vcs.EffectMerge:
	default:
		return fmt.Errorf("vcs %s: unsupported effect %q", v.name, eff.Kind)
	}
	pr, err := v.findPR(ctx, repo, branch)
	if err != nil {
		return err
	}
	if pr == nil || (pr.State != "open" && eff.Kind != vcs.EffectPRMirrorStage) {
		return fmt.Errorf("no open pull request for %s %s", repo, branch)
	}
	switch eff.Kind {
	case vcs.EffectReviewPut:
		return v.review(ctx, repo, pr, eff)
	case vcs.EffectPRRequestReviewers:
		return v.requestReviewers(ctx, repo, pr, eff)
	case vcs.EffectPRResolveThreads:
		return v.resolveThreads(ctx, eff)
	case vcs.EffectPRMirrorStage:
		return v.mirrorStage(ctx, repo, pr, str(eff.Args["value"]))
	case vcs.EffectBranchUpdate:
		if err := checkHead(eff, pr.Head.SHA); err != nil {
			return err
		}
		_, err := v.c.Do(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/update-branch", repo, pr.Number),
			map[string]string{"expected_head_sha": pr.Head.SHA}, nil)
		return err
	default: // merge
		if _, ok := eff.Expect["head"]; !ok {
			return errors.New("merge requires expect.head")
		}
		if err := checkHead(eff, pr.Head.SHA); err != nil {
			return err
		}
		_, err := v.c.Do(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, pr.Number),
			map[string]string{"sha": str(eff.Expect["head"]), "merge_method": "merge"}, nil)
		return err
	}
}

func checkHead(eff core.Effect, actual string) error {
	if want, ok := eff.Expect["head"]; ok && str(want) != actual {
		return &core.PreconditionError{EffectKey: eff.Key, Field: "head", Want: want, Got: actual}
	}
	return nil
}

func (v *VCS) open(ctx context.Context, repo, branch string, eff core.Effect) error {
	owner, _, _ := strings.Cut(repo, "/")
	q := url.Values{"head": {owner + ":" + branch}, "state": {"open"}}
	existing, err := getAll[ghPR](ctx, v.c, "/repos/"+repo+"/pulls?"+q.Encode())
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return nil
	}
	base := str(eff.Args["base"])
	if base == "" {
		var info struct {
			DefaultBranch string `json:"default_branch"`
		}
		if _, err := v.c.Do(ctx, http.MethodGet, "/repos/"+repo, nil, &info); err != nil {
			return err
		}
		base = info.DefaultBranch
	}
	body := map[string]any{"title": str(eff.Args["title"]), "head": branch, "base": base, "body": str(eff.Args["body"])}
	if body["title"] == "" {
		body["title"] = branch
	}
	if d, ok := eff.Args["draft"].(bool); ok {
		body["draft"] = d
	}
	_, err = v.c.Do(ctx, http.MethodPost, "/repos/"+repo+"/pulls", body, nil)
	return err
}

func (v *VCS) review(ctx context.Context, repo string, pr *ghPR, eff core.Effect) error {
	if err := checkHead(eff, pr.Head.SHA); err != nil {
		return err
	}
	focus := str(eff.Args["focus"])
	verdict := strings.ReplaceAll(strings.ToLower(str(eff.Args["verdict"])), "-", "_")
	switch verdict {
	case "approve", "request_changes", "comment":
	case "":
		verdict = "comment"
	default:
		return fmt.Errorf("review.put: unknown verdict %q", verdict)
	}
	rs, err := v.reviews(ctx, repo, pr.Number)
	if err != nil {
		return err
	}
	for _, r := range rs {
		if r.IsBot && r.Head == pr.Head.SHA && r.Focus == focus && reviewRe.MatchString(r.Body) {
			return nil
		}
	}
	body := strings.TrimSpace(str(eff.Args["body"]) + "\n\n" + marker(focus, pr.Head.SHA, verdict))
	_, err = v.c.Do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, pr.Number),
		map[string]string{"commit_id": pr.Head.SHA, "body": body, "event": "COMMENT"}, nil)
	return err
}

func (v *VCS) requestReviewers(ctx context.Context, repo string, pr *ghPR, eff core.Effect) error {
	names := trackerkit.StrList(eff.Args["reviewers"])
	if len(names) == 0 {
		names = trackerkit.StrList(eff.Args["value"])
	}
	if len(names) == 0 {
		return errors.New("pr.request_reviewers requires reviewers")
	}
	_, err := v.c.Do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/requested_reviewers", repo, pr.Number),
		map[string]any{"reviewers": names}, nil)
	return err
}

func (v *VCS) mirrorStage(ctx context.Context, repo string, pr *ghPR, stage string) error {
	if stage == "" {
		return errors.New("pr.mirror_stage requires a value")
	}
	var is struct {
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	path := fmt.Sprintf("/repos/%s/issues/%d", repo, pr.Number)
	if _, err := v.c.Do(ctx, http.MethodGet, path, nil, &is); err != nil {
		return err
	}
	want := v.labelPrefix + stage
	alreadySet := false
	for _, l := range is.Labels {
		if l.Name == want {
			alreadySet = true
		} else if strings.HasPrefix(l.Name, v.labelPrefix) {
			_, err := v.c.Do(ctx, http.MethodDelete, path+"/labels/"+url.PathEscape(l.Name), nil, nil)
			var he *trackerkit.HTTPError
			if err != nil && (!errors.As(err, &he) || he.Status != http.StatusNotFound) {
				return err
			}
		}
	}
	if alreadySet {
		return nil
	}
	_, err := v.c.Do(ctx, http.MethodPost, path+"/labels", map[string]any{"labels": []string{want}}, nil)
	return err
}

type ghPollPR struct {
	Number    int        `json:"number"`
	State     string     `json:"state"`
	Draft     bool       `json:"draft"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	MergedAt  *time.Time `json:"merged_at"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

type ghWorkflowRun struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Conclusion string    `json:"conclusion"`
	HeadBranch string    `json:"head_branch"`
	HeadSHA    string    `json:"head_sha"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// PollEvents reads one page of recently updated pull requests, their reviews and the completed
// workflow runs of repo, and turns what changed at or after since into wake events with
// Air-compatible filter data. Comment-only reviews are dropped, as the Air Gateway does.
// shortcut: one page (30 PRs, 20 runs) per poll; a burst above that between polls is missed.
func (v *VCS) PollEvents(ctx context.Context, repo core.RepoSpec, since time.Time) ([]core.Event, error) {
	r, err := slug(repo)
	if err != nil {
		return nil, err
	}
	var prs []ghPollPR
	if _, err := v.c.Do(ctx, http.MethodGet, "/repos/"+r+"/pulls?state=all&sort=updated&direction=desc&per_page=30", nil, &prs); err != nil {
		return nil, err
	}
	var out []core.Event
	add := func(kind string, at time.Time, data map[string]any, key ...string) {
		data["repo"] = r
		out = append(out, core.Event{Key: core.EffectKey(append([]string{"github", kind, r}, key...)...), Kind: kind, Data: data, At: at})
	}
	for _, p := range prs {
		if p.UpdatedAt.Before(since) {
			break // sorted by update time, newest first
		}
		n := fmt.Sprint(p.Number)
		labels := make([]string, 0, len(p.Labels))
		for _, l := range p.Labels {
			labels = append(labels, l.Name)
		}
		prData := func() map[string]any {
			return map[string]any{"pr_number": p.Number, "branch": p.Head.Ref, "head": p.Head.SHA,
				"is_pr_draft": p.Draft, "pr_author": p.User.Login, "labels": labels}
		}
		opened := !p.CreatedAt.Before(since)
		if opened {
			add(vcs.EventPROpened, p.CreatedAt, prData(), n)
		}
		if p.MergedAt != nil && !p.MergedAt.Before(since) {
			add(vcs.EventPRMerged, *p.MergedAt, prData(), n)
		}
		if p.State != "open" {
			continue
		}
		if !opened {
			// shortcut: any update of an open PR counts as a push; the head in the key makes it one event per head.
			add(vcs.EventPRPush, p.UpdatedAt, prData(), n, p.Head.SHA)
		}
		var reviews []ghReview
		if _, err := v.c.Do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d/reviews?per_page=%d", r, p.Number, perPage), nil, &reviews); err != nil {
			return nil, err
		}
		for _, rv := range reviews {
			if rv.State != "APPROVED" && rv.State != "CHANGES_REQUESTED" || rv.SubmittedAt.Before(since) {
				continue
			}
			add(vcs.EventPRReviewed, rv.SubmittedAt, map[string]any{"pr_number": p.Number, "branch": p.Head.Ref, "head": rv.Commit,
				"review_state": strings.ToLower(rv.State), "reviewer": rv.User.Login, "pr_author": p.User.Login, "is_pr_draft": p.Draft},
				n, fmt.Sprint(rv.ID))
		}
	}
	var runs struct {
		WorkflowRuns []ghWorkflowRun `json:"workflow_runs"`
	}
	if _, err := v.c.Do(ctx, http.MethodGet, "/repos/"+r+"/actions/runs?status=completed&per_page=20", nil, &runs); err != nil {
		return nil, err
	}
	for _, wr := range runs.WorkflowRuns {
		switch wr.Conclusion {
		case "failure", "timed_out", "startup_failure":
		default:
			continue
		}
		if wr.UpdatedAt.Before(since) {
			continue
		}
		add(vcs.EventCIUpdated, wr.UpdatedAt, map[string]any{"conclusion": wr.Conclusion, "workflow_name": wr.Name,
			"branch": wr.HeadBranch, "head": wr.HeadSHA}, fmt.Sprint(wr.ID), wr.Conclusion)
	}
	return out, nil
}
