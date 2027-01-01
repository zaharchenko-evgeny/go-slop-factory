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
	c           *client
	ciClient    *client // optional read-only token (extra.ci_token_env) used only for check-runs/status reads
	labelPrefix string
	userMap     map[string]string // optional tracker-login -> GitHub-login mapping (extra.user_map)
}

// NewVCS builds the adapter. cfg.Extra["label_prefix"] (default "stage:") is used by pr.mirror_stage,
// and cfg.Extra["ci_token_env"] names an optional read-only token used for check-runs and commit status reads.
func NewVCS(name string, cfg vcs.Config) (*VCS, error) {
	c, err := newClient(cfg.URL, defaultURL, cfg.TokenEnv, cfg.Extra)
	if err != nil {
		return nil, fmt.Errorf("vcs %q: %w", name, err)
	}
	ciClient, err := newCIClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("vcs %q ci_token_env: %w", name, err)
	}
	prefix := trackerkit.Str(cfg.Extra["label_prefix"])
	if prefix == "" {
		prefix = "stage:"
	}
	return &VCS{name: name, c: c, ciClient: ciClient, labelPrefix: prefix, userMap: parseUserMap(cfg.Extra["user_map"])}, nil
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
	Assignees []struct {
		Login string `json:"login"`
	} `json:"assignees"`
	Head struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

type ghReview struct {
	ID          int64     `json:"id"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	Commit      string    `json:"commit_id"`
	User        ghUser    `json:"user"`
	Association string    `json:"author_association"`
	SubmittedAt time.Time `json:"submitted_at"`
}

var reviewRe = regexp.MustCompile(`<!-- factory:review focus=(\S*) head=(\S+) verdict=(\S+)(?: by=(\S+))? -->`)

// marker signs a review of the factory. agent is the agent whose verdict it is, if one is known.
func marker(focus, head, verdict, agent string) string {
	by := ""
	if agent != "" {
		by = " by=" + url.QueryEscape(agent)
	}
	return fmt.Sprintf("<!-- factory:review focus=%s head=%s verdict=%s%s -->", focus, head, verdict, by)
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

// coreReview reads a review. A marker counts only in what the factory itself wrote.
func (v *VCS) coreReview(ctx context.Context, repo string, r ghReview) (vcs.Review, error) {
	outsider, err := v.c.outsider(ctx, repo, r.User, r.Association)
	if err != nil {
		return vcs.Review{}, err
	}
	rv := vcs.Review{ID: fmt.Sprint(r.ID), Author: r.User.Login, Body: r.Body, Head: r.Commit, CreatedAt: r.SubmittedAt,
		IsBot: r.User.Type == "Bot", Outsider: outsider}
	switch r.State {
	case "APPROVED":
		rv.Verdict = "approve"
	case "CHANGES_REQUESTED":
		rv.Verdict = "request_changes"
	default:
		rv.Verdict = "comment"
	}
	m := reviewRe.FindStringSubmatch(r.Body)
	if m == nil || outsider {
		return rv, nil
	}
	own, err := v.c.own(ctx, r.User)
	if err != nil {
		return vcs.Review{}, err
	}
	if own {
		rv.Focus, rv.Head, rv.Verdict, rv.IsBot = m[1], m[2], m[3], true
		if rv.Agent, err = url.QueryUnescape(m[4]); err != nil {
			rv.Agent = ""
		}
	}
	return rv, nil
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
	v.c.cache.invalidateSnapshots()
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
	case vcs.EffectReviewPut, vcs.EffectPRRequestReviewers, vcs.EffectPRAssign, vcs.EffectPRResolveThreads, vcs.EffectPRMirrorStage, vcs.EffectBranchUpdate, vcs.EffectMerge:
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
	case vcs.EffectPRAssign:
		return v.assign(ctx, repo, pr, eff)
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
		return v.merge(ctx, repo, pr, eff)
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
	agent := vcs.ReviewAgent(eff)
	for _, r := range rs {
		m := reviewRe.FindStringSubmatch(r.Body)
		if m != nil && !r.Outsider && m[1] == focus && m[2] == pr.Head.SHA && m[4] == url.QueryEscape(agent) {
			return nil
		}
	}
	body := strings.TrimSpace(str(eff.Args["body"]) + "\n\n" + marker(focus, pr.Head.SHA, verdict, agent))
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
