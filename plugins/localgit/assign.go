package localgit

import (
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func addReviewers(pr *prRecord, eff core.Effect) bool {
	names := trackerkit.StrList(eff.Args["reviewers"])
	if len(names) == 0 {
		names = trackerkit.StrList(eff.Args["value"])
	}
	changed := false
	for _, n := range names {
		if n != "" && !slices.Contains(pr.Reviewers, n) {
			pr.Reviewers = append(pr.Reviewers, n)
			changed = true
		}
	}
	return changed
}

func addAssignees(pr *prRecord, eff core.Effect) bool {
	names := trackerkit.StrList(eff.Args["assignees"])
	if len(names) == 0 {
		names = trackerkit.StrList(eff.Args["value"])
	}
	changed := false
	for _, n := range names {
		if n != "" && !slices.Contains(pr.Assignees, n) {
			pr.Assignees = append(pr.Assignees, n)
			changed = true
		}
	}
	return changed
}
