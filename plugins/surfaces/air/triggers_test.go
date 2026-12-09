package air_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/surfaces/air"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func mapper(t *testing.T, adapter string) air.TriggerMapper {
	t.Helper()
	reg := core.NewRegistry()
	if err := reg.Register(air.Plugin()); err != nil {
		t.Fatal(err)
	}
	fn, ok := core.LookupSlot[air.TriggerMapper](reg, air.TriggerMapperSlot, adapter)
	if !ok {
		t.Fatalf("no %s mapper", adapter)
	}
	return fn
}

func ev(source, eventType string, filters map[string]string) []air.Trigger {
	return []air.Trigger{{TriggerType: "EVENT", Source: source, EventType: eventType, Filters: filters}}
}

type mapCase struct {
	name string
	req  air.TriggerRequest
	want []air.Trigger // nil: not handled
}

func runCases(t *testing.T, fn air.TriggerMapper, cases []mapCase) {
	t.Helper()
	for _, c := range cases {
		got, ok := fn(c.req)
		if ok != (c.want != nil) || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v ok=%v, want %+v", c.name, got, ok, c.want)
		}
	}
}

func TestGitHubMapper(t *testing.T) {
	filters := core.NodeSpec{Filters: map[string]string{"is_pr_draft": "false", "reviewer": "bot", "unknown": "x"}}
	tracker := trackerkit.Config{LabelPrefix: "stage:"}
	runCases(t, mapper(t, "github"), []mapCase{
		{"pr.opened", air.TriggerRequest{Event: vcs.EventPROpened, Spec: filters, Via: "vcs"},
			ev("github", "pull_request.opened", map[string]string{"is_pr_draft": "false", "reviewer": "bot"})},
		{"pr.pushed", air.TriggerRequest{Event: vcs.EventPRPush, Via: "vcs"}, ev("github", "pull_request.synchronize", nil)},
		{"pr.reviewed", air.TriggerRequest{Event: vcs.EventPRReviewed, Spec: core.NodeSpec{Filters: map[string]string{"review_state": "approved"}}, Via: "vcs"},
			ev("github", "pull_request_review.submitted", map[string]string{"review_state": "approved"})},
		{"pr.merged", air.TriggerRequest{Event: vcs.EventPRMerged, Via: "vcs"}, ev("github", "pull_request.merged", nil)},
		{"ci.updated", air.TriggerRequest{Event: vcs.EventCIUpdated, Spec: core.NodeSpec{Filters: map[string]string{"workflow_name": "CI"}}, Via: "vcs"},
			ev("github", "workflow_run.failed", map[string]string{"workflow_name": "CI"})},
		{"label on a task", air.TriggerRequest{Event: trackerkit.EventLabelAdded, Via: "tracker"}, ev("github", "issues.labeled", nil)},
		{"label on a PR", air.TriggerRequest{Event: trackerkit.EventLabelAdded, Via: "vcs"}, ev("github", "pull_request.labeled", nil)},
		{"stage via tracker", air.TriggerRequest{Event: core.EventStageChanged, Via: "tracker", Tracker: tracker},
			ev("github", "issues.labeled", map[string]string{"label": "stage:"})},
		{"stage label filter wins", air.TriggerRequest{Event: core.EventStageChanged, Via: "tracker", Tracker: tracker, Spec: core.NodeSpec{Filters: map[string]string{"label": "stage:todo"}}},
			ev("github", "issues.labeled", map[string]string{"label": "stage:todo"})},
		{"stage via vcs", air.TriggerRequest{Event: core.EventStageChanged, Via: "vcs"}, nil},
		{"native ready_for_review", air.TriggerRequest{Event: "pull_request.ready_for_review", Via: "vcs"}, ev("github", "pull_request.ready_for_review", nil)},
		{"native review_requested", air.TriggerRequest{Event: "pull_request.review_requested", Spec: core.NodeSpec{Filters: map[string]string{"requested_reviewer": "me"}}, Via: "vcs"},
			ev("github", "pull_request.review_requested", map[string]string{"requested_reviewer": "me"})},
		{"native job", air.TriggerRequest{Event: "workflow_job.failed", Spec: core.NodeSpec{Filters: map[string]string{"job_name": "test"}}, Via: "vcs"},
			ev("github", "workflow_job.failed", map[string]string{"job_name": "test"})},
		{"native issues on tracker", air.TriggerRequest{Event: "issues.opened", Via: "tracker"}, ev("github", "issues.opened", nil)},
		{"native issues on vcs", air.TriggerRequest{Event: "issues.opened", Via: "vcs"}, nil},
		{"not an Air event", air.TriggerRequest{Event: core.EventRunFinished, Via: "vcs"}, nil},
	})
}

func TestGitLabMapper(t *testing.T) {
	runCases(t, mapper(t, "gitlab"), []mapCase{
		{"pr.merged", air.TriggerRequest{Event: vcs.EventPRMerged, Via: "vcs", Spec: core.NodeSpec{Filters: map[string]string{"pr_author": "ann"}}},
			ev("gitlab", "pull_request.merged", map[string]string{"pr_author": "ann"})},
		{"pr.opened", air.TriggerRequest{Event: vcs.EventPROpened, Via: "vcs"}, ev("gitlab", "pull_request.opened", nil)},
	})
}

func TestYouTrackMapper(t *testing.T) {
	tracker := trackerkit.Config{Project: "FX"}
	runCases(t, mapper(t, "youtrack"), []mapCase{
		{"stage", air.TriggerRequest{Event: core.EventStageChanged, Tracker: tracker, Spec: core.NodeSpec{Filters: map[string]string{"state": "Open", "assignee": "bot"}}},
			ev("youtrack", "issueUpdated", map[string]string{"state": "Open", "assignee": "bot", "projectShortName": "FX"})},
		{"label as tag", air.TriggerRequest{Event: trackerkit.EventLabelAdded, Spec: core.NodeSpec{Filters: map[string]string{"label": "ai"}}},
			ev("youtrack", "issueUpdated", map[string]string{"tag": "ai"})},
		{"manual", air.TriggerRequest{Event: core.EventManual}, ev("youtrack", "issueUpdated", nil)},
		{"native created", air.TriggerRequest{Event: "issueCreated", Tracker: tracker, Spec: core.NodeSpec{Filters: map[string]string{
			"summaryMatch": "bug", "tagsAll": "a,b", "tagsAny": "c", "tagsNone": "d", "summary": "x", "projectShortName": "OTHER"}}},
			ev("youtrack", "issueCreated", map[string]string{"summaryMatch": "bug", "tagsAll": "a,b", "tagsAny": "c", "tagsNone": "d", "summary": "x", "projectShortName": "OTHER"})},
		{"native updated", air.TriggerRequest{Event: "issueUpdated"}, ev("youtrack", "issueUpdated", nil)},
		{"pr event", air.TriggerRequest{Event: vcs.EventPROpened}, nil},
	})
}

func TestJiraMapper(t *testing.T) {
	runCases(t, mapper(t, "jira"), []mapCase{
		{"native created", air.TriggerRequest{Event: "jira:issue_created"}, ev("jira", "jira:issue_created", nil)},
		{"label", air.TriggerRequest{Event: trackerkit.EventLabelAdded, Spec: core.NodeSpec{Filters: map[string]string{"label": "ai", "state": "x"}}},
			ev("jira", "jira:issue_updated", map[string]string{"label": "ai"})},
		{"stage", air.TriggerRequest{Event: core.EventStageChanged}, ev("jira", "jira:issue_updated", nil)},
		{"pr event", air.TriggerRequest{Event: vcs.EventPRMerged}, nil},
	})
}

func TestAirIntervalScheduleParser(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(air.Plugin()); err != nil {
		t.Fatal(err)
	}
	utc := func(s string) time.Time {
		tm, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	fires := func(expr, tz, from string, want ...string) {
		t.Helper()
		s, err := core.ParseSchedule(reg, expr, tz)
		if err != nil {
			t.Fatalf("ParseSchedule(%q): %v", expr, err)
		}
		at := utc(from)
		for _, w := range want {
			at = s.Next(at)
			if !at.Equal(utc(w)) {
				t.Fatalf("%q after %s: got %s, want %s", expr, from, at.UTC().Format(time.RFC3339), w)
			}
		}
	}

	fires("interval: 30 */6 *", "", "2026-01-01T00:00:00Z", "2026-01-01T00:30:00Z", "2026-01-01T06:30:00Z", "2026-01-01T12:30:00Z")
	fires("interval: */45 * *", "", "2026-01-01T00:00:00Z", "2026-01-01T00:45:00Z", "2026-01-01T01:30:00Z")
	// Days count from 1970-01-01: 2026-01-01 is day 20454, so the next multiple of 100 is 2026-02-16.
	fires("interval: 1 12 */100", "", "2026-01-01T00:00:00Z", "2026-02-16T12:01:00Z", "2026-05-27T12:01:00Z")
	fires("interval: 0 9 */1", "Europe/Berlin", "2026-01-01T00:00:00Z", "2026-01-01T08:00:00Z")

	for _, bad := range []string{
		"interval: */0 * *", "interval: * */2 *", "interval: */5 3 *", "interval: 5 6 7",
		"interval: 5 6 *", "interval: 60 */2 *", "interval: 1 24 */2", "interval: 1 2", "interval: */x * *", "interval:30m",
	} {
		if _, err := core.ParseSchedule(reg, bad, ""); err == nil {
			t.Errorf("ParseSchedule(%q) accepted", bad)
		}
	}
}
