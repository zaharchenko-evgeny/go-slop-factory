package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func (v *VCS) merge(ctx context.Context, repo string, pr *ghPR, eff core.Effect) error {
	if _, ok := eff.Expect["head"]; !ok {
		return errors.New("merge requires expect.head")
	}
	if err := checkHead(eff, pr.Head.SHA); err != nil {
		return err
	}
	method := str(eff.Args["method"])
	if method == "" {
		method = v.repoMergeMethod(ctx, repo)
	}
	_, err := v.c.Do(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, pr.Number),
		map[string]string{"sha": str(eff.Expect["head"]), "merge_method": method}, nil)
	return err
}

// repoMergeMethod picks the method the repository allows, so a merge does not fail on a repo with
// merge commits disabled. The fallback keeps the historical behavior when settings are unreadable.
func (v *VCS) repoMergeMethod(ctx context.Context, repo string) string {
	var settings struct {
		AllowMergeCommit bool `json:"allow_merge_commit"`
		AllowSquashMerge bool `json:"allow_squash_merge"`
		AllowRebaseMerge bool `json:"allow_rebase_merge"`
	}
	if _, err := v.c.Do(ctx, http.MethodGet, "/repos/"+repo, nil, &settings); err != nil {
		return "merge"
	}
	switch {
	case settings.AllowMergeCommit:
		return "merge"
	case settings.AllowSquashMerge:
		return "squash"
	case settings.AllowRebaseMerge:
		return "rebase"
	}
	return "merge"
}
