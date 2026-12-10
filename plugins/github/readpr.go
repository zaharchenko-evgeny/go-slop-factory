package github

import (
	"context"
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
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
