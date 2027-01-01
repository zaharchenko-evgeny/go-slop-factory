package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// changedIssues lists the issues updated since the given time, newest first. The request is always the
// same, without `since`, so GitHub answers 304 for free while nothing changes.
func (t *Tracker) changedIssues(ctx context.Context, scope map[string]string, since time.Time) ([]ghIssue, error) {
	q := url.Values{"state": {"all"}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {strconv.Itoa(pollPage)}}
	if l := scopeLabels(scope); l != "" {
		q.Set("labels", l)
	}
	var out []ghIssue
	for page := 1; ; page++ {
		q.Set("page", strconv.Itoa(page))
		var chunk []ghIssue
		if _, err := t.c.Do(ctx, http.MethodGet, t.path("/issues?%s", q.Encode()), nil, &chunk); err != nil {
			return nil, err
		}
		for _, i := range chunk {
			if i.UpdatedAt.Before(since) {
				return out, nil
			}
			if i.PullRequest == nil {
				out = append(out, i)
			}
		}
		if len(chunk) < pollPage {
			return out, nil
		}
	}
}

func (t *Tracker) Poll(ctx context.Context, scope map[string]string, since time.Time) ([]core.Event, error) {
	if err := t.c.spare(); err != nil {
		return nil, err
	}
	var issues []ghIssue
	var err error
	if since.IsZero() {
		issues, err = t.listIssues(ctx, scope)
	} else {
		// GitHub rounds times to seconds and lists a change with a delay. Event keys drop the repeats.
		since = since.Add(-pollOverlap)
		issues, err = t.changedIssues(ctx, scope, since)
	}
	if err != nil {
		return nil, err
	}
	var out []core.Event
	for _, i := range issues {
		id := strconv.Itoa(i.Number)
		ref := core.TaskRef{Tracker: t.name, ID: id}
		out = append(out, core.Event{
			Key:  core.EffectKey(core.EventStageChanged, t.name, id, i.UpdatedAt.Format(time.RFC3339Nano)),
			Kind: core.EventStageChanged, Task: ref, At: i.UpdatedAt,
			Data: map[string]any{"stage": t.stageOf(i.labelNames())},
		})
		cs, err := t.comments(ctx, id)
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			if c.CreatedAt.Before(since) {
				continue
			}
			cc, err := t.coreComment(ctx, c)
			if err != nil {
				return nil, err
			}
			if cc.IsBot || cc.Outsider {
				continue
			}
			out = append(out, core.Event{
				Key:  core.EffectKey(trackerkit.EventHumanComment, t.name, id, cc.ID),
				Kind: trackerkit.EventHumanComment, Task: ref, At: c.CreatedAt,
				Data: map[string]any{"comment_id": cc.ID, "author": cc.Author},
			})
		}
	}
	return out, nil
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

// Watched implements core.Watcher: Poll reports every change of an issue, and only open blockers and
// children make one issue depend on others.
func (t *Tracker) Watched(_ string, facts core.Facts) (on []core.TaskRef, ok bool) {
	info := trackerkit.ReadTaskData(facts.Task)
	var ids []string
	if !info.BlockersClosed {
		ids = append(ids, info.Blockers...)
	}
	if !info.ChildrenClosed {
		ids = append(ids, info.Children...)
	}
	for _, id := range ids {
		on = append(on, core.TaskRef{Tracker: t.name, ID: id})
	}
	return on, true
}

// PollEvents reads one page of recently updated pull requests, their reviews and the completed
// workflow runs of repo, and turns what changed at or after since into wake events with
// Air-compatible filter data. Comment-only reviews and runs that passed come as pr.updated. The requests
// are always the same, so GitHub answers 304 for free while nothing changes. An error comes with the
// events read before it.
// shortcut: one page (30 PRs, 50 runs) per poll; a burst above that waits for the next full check.
func (v *VCS) PollEvents(ctx context.Context, repo core.RepoSpec, since time.Time) ([]core.Event, error) {
	r, err := slug(repo)
	if err != nil {
		return nil, err
	}
	if err := v.c.spare(); err != nil {
		return nil, err
	}
	var out []core.Event
	add := func(kind string, at time.Time, data map[string]any, keyParts ...string) {
		data["repo"] = r
		out = append(out, core.Event{Key: core.EffectKey(append([]string{"github", kind, r}, keyParts...)...), Kind: kind, Data: data, At: at})
	}
	err = errors.Join(v.pollPRs(ctx, r, since, add), v.pollRuns(ctx, r, since, add))
	if len(out) > 0 {
		// Whatever changed must be visible to the facts read that handles these events.
		v.c.cache.invalidateSnapshots()
	}
	return out, err
}

type addEvent func(kind string, at time.Time, data map[string]any, keyParts ...string)

func (v *VCS) pollPRs(ctx context.Context, r string, since time.Time, add addEvent) error {
	var prs []ghPollPR
	if _, err := v.c.Do(ctx, http.MethodGet, "/repos/"+r+"/pulls?state=all&sort=updated&direction=desc&per_page=30", nil, &prs); err != nil {
		return err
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
		if p.MergedAt == nil && p.UpdatedAt.After(p.CreatedAt) {
			add(vcs.EventPRUpdated, p.UpdatedAt, prData(), n, p.UpdatedAt.UTC().Format(time.RFC3339))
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
			return err
		}
		for _, rv := range reviews {
			if rv.State != "APPROVED" && rv.State != "CHANGES_REQUESTED" || rv.SubmittedAt.Before(since) {
				continue
			}
			if outsider, err := v.c.outsider(ctx, r, rv.User, rv.Association); err != nil {
				return err
			} else if outsider {
				continue
			}
			add(vcs.EventPRReviewed, rv.SubmittedAt, map[string]any{"pr_number": p.Number, "branch": p.Head.Ref, "head": rv.Commit,
				"review_state": strings.ToLower(rv.State), "reviewer": rv.User.Login, "pr_author": p.User.Login, "is_pr_draft": p.Draft},
				n, fmt.Sprint(rv.ID))
		}
	}
	return nil
}

func (v *VCS) pollRuns(ctx context.Context, r string, since time.Time, add addEvent) error {
	var runs struct {
		WorkflowRuns []ghWorkflowRun `json:"workflow_runs"`
	}
	if _, err := v.c.Do(ctx, http.MethodGet, "/repos/"+r+"/actions/runs?status=completed&per_page=50", nil, &runs); err != nil {
		return err
	}
	for _, wr := range runs.WorkflowRuns {
		if wr.UpdatedAt.Before(since) {
			continue
		}
		kind := vcs.EventPRUpdated
		switch wr.Conclusion {
		case "failure", "timed_out", "startup_failure":
			kind = vcs.EventCIUpdated
		}
		add(kind, wr.UpdatedAt, map[string]any{"conclusion": wr.Conclusion, "workflow_name": wr.Name,
			"branch": wr.HeadBranch, "head": wr.HeadSHA}, fmt.Sprint(wr.ID), wr.Conclusion)
	}
	return nil
}
