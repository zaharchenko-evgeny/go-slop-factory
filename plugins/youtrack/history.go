package youtrack

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const activityFld = "timestamp,author(login),added(name)"

type ytActivity struct {
	Timestamp int64 `json:"timestamp"`
	Author    struct {
		Login string `json:"login"`
	} `json:"author"`
	Added []struct {
		Name string `json:"name"`
	} `json:"added"`
}

func quote(v string) string {
	if v != "" && strings.IndexFunc(v, func(r rune) bool {
		return !(r == '-' || r == '_' || r == '.' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'))
	}) < 0 {
		return v
	}
	return "{" + v + "}"
}

// loadStageHistory populates StageSince, StageAttempts, and History from YouTrack's TagsCategory
// activities so reconcile working-stage timeouts and waiting-stage age checks work on YouTrack.
// Falls back to the issue's Updated timestamp if activities cannot be read.
func (t *Tracker) loadStageHistory(ctx context.Context, is ytIssue, f *core.TaskFacts, info *trackerkit.TaskInfo) {
	if f.Stage == "" {
		return
	}
	var acts []ytActivity
	p := "/api/issues/" + url.PathEscape(f.ID) + "/activities?categories=TagsCategory&fields=" + url.QueryEscape(activityFld) + "&$top=1000"
	if _, err := t.c.Do(ctx, http.MethodGet, p, nil, &acts); err != nil {
		if is.Updated > 0 {
			f.StageSince = ms(is.Updated)
			f.StageAttempts = 1
		}
		return
	}
	sort.Slice(acts, func(a, b int) bool { return acts[a].Timestamp < acts[b].Timestamp })
	var enteredCurrent, lastActivity time.Time
	attempts := 0
	inCurrent := false
	for _, a := range acts {
		if a.Timestamp <= 0 {
			continue
		}
		at := ms(a.Timestamp)
		for _, tag := range a.Added {
			if st, ok := t.stages.Parse(t.prefix, tag.Name); ok {
				info.History = append(info.History, trackerkit.StageTransition{Stage: st, At: at, By: a.Author.Login})
				if st == f.Stage {
					if !inCurrent {
						f.StageVisits++
						attempts = 1
						inCurrent = true
					} else {
						attempts++
					}
					enteredCurrent = at
					if at.After(lastActivity) {
						lastActivity = at
					}
				} else {
					inCurrent = false
					attempts = 0
				}
				continue
			}
			// A dispatch tag re-added after entering the current stage (e.g. factory:implement-small)
			// resets the stage timeout clock and counts as another consecutive attempt in this stage.
			if inCurrent && !enteredCurrent.IsZero() && at.After(enteredCurrent) && strings.HasPrefix(tag.Name, t.prefix) && tag.Name != trackerkit.LessonLabel {
				attempts++
				if at.After(lastActivity) {
					lastActivity = at
				}
			}
		}
	}
	if !lastActivity.IsZero() {
		f.StageSince = lastActivity
		f.StageAttempts = attempts
	} else if is.Updated > 0 {
		f.StageSince = ms(is.Updated)
		f.StageAttempts = 1
	}
}
