package github

import (
	"reflect"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func triggerMapper(t *testing.T, adapter string) triggerkit.Mapper {
	t.Helper()
	reg := core.NewRegistry()
	if err := reg.Register(Plugin()); err != nil {
		t.Fatal(err)
	}
	fn, ok := triggerkit.Lookup(reg, core.DomainCore, adapter)
	if !ok {
		t.Fatalf("no %s trigger mapper", adapter)
	}
	return fn
}

func native(source, eventType string, filters map[string]string) []triggerkit.Native {
	return []triggerkit.Native{{Source: source, Type: eventType, Filters: filters}}
}

type triggerCase struct {
	name string
	req  triggerkit.Request
	want []triggerkit.Native // nil: not handled
}

func runTriggerCases(t *testing.T, fn triggerkit.Mapper, cases []triggerCase) {
	t.Helper()
	for _, c := range cases {
		got, ok := fn(c.req)
		if ok != (c.want != nil) || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v ok=%v, want %+v", c.name, got, ok, c.want)
		}
	}
}

func TestGitHubMapper(t *testing.T) {
	filters := map[string]string{"is_pr_draft": "false", "pr_author": "jetbrains-air[bot]", "reviewer": "bot", "unknown": "x"}
	tracker := trackerkit.Config{LabelPrefix: "stage:"}
	runTriggerCases(t, triggerMapper(t, "github"), []triggerCase{
		{"pr.opened", triggerkit.Request{Event: vcs.EventPROpened, Filters: filters, Via: triggerkit.ViaVCS},
			native("github", "pull_request.opened", map[string]string{"is_pr_draft": "false", "pr_author": "jetbrains-air[bot]"})},
		{"pr.pushed", triggerkit.Request{Event: vcs.EventPRPush, Filters: map[string]string{"pr_author": "jetbrains-air[bot]", "sender_type": "User", "label": "ignored"}, Via: triggerkit.ViaVCS},
			native("github", "pull_request.synchronize", map[string]string{"pr_author": "jetbrains-air[bot]", "sender_type": "User"})},
		{"pr.reviewed", triggerkit.Request{Event: vcs.EventPRReviewed, Filters: map[string]string{"pr_author": "jetbrains-air[bot]", "review_state": "approved"}, Via: triggerkit.ViaVCS},
			native("github", "pull_request_review.submitted", map[string]string{"pr_author": "jetbrains-air[bot]", "review_state": "approved"})},
		{"pr.merged", triggerkit.Request{Event: vcs.EventPRMerged, Via: triggerkit.ViaVCS}, native("github", "pull_request.merged", nil)},
		{"ci.updated", triggerkit.Request{Event: vcs.EventCIUpdated, Filters: map[string]string{"workflow_name": "CI", "pr_author": "ignored"}, Via: triggerkit.ViaVCS},
			native("github", "workflow_run.failed", map[string]string{"workflow_name": "CI"})},
		{"label on a task", triggerkit.Request{Event: trackerkit.EventLabelAdded, Via: triggerkit.ViaTracker}, native("github", "issues.labeled", nil)},
		{"label per when label", triggerkit.Request{Event: trackerkit.EventLabelAdded, Labels: []string{"ask-human"}, Via: triggerkit.ViaTracker},
			native("github", "issues.labeled", map[string]string{"label": "ask-human"})},
		{"label on a PR", triggerkit.Request{Event: trackerkit.EventLabelAdded, Via: triggerkit.ViaVCS}, native("github", "pull_request.labeled", nil)},
		{"stage via tracker", triggerkit.Request{Event: core.EventStageChanged, Via: triggerkit.ViaTracker, Tracker: tracker},
			native("github", "issues.labeled", map[string]string{"label": "stage:"})},
		{"stage per when stage", triggerkit.Request{Event: core.EventStageChanged, Via: triggerkit.ViaTracker, Tracker: tracker, Stages: []string{"triage", "blocked"}},
			[]triggerkit.Native{
				{Source: "github", Type: "issues.labeled", Filters: map[string]string{"label": "stage:triage"}},
				{Source: "github", Type: "issues.labeled", Filters: map[string]string{"label": "stage:blocked"}},
			}},
		{"stage label filter wins", triggerkit.Request{Event: core.EventStageChanged, Via: triggerkit.ViaTracker, Tracker: tracker, Filters: map[string]string{"label": "stage:todo"}},
			native("github", "issues.labeled", map[string]string{"label": "stage:todo"})},
		{"stage via vcs", triggerkit.Request{Event: core.EventStageChanged, Via: triggerkit.ViaVCS}, nil},
		{"comment by a person", triggerkit.Request{Event: trackerkit.EventHumanComment, Via: triggerkit.ViaTracker, Filters: map[string]string{"label": "ready"}},
			native("github", "issue_comment.created", map[string]string{"label": "ready"})},
		{"comment via vcs", triggerkit.Request{Event: trackerkit.EventHumanComment, Via: triggerkit.ViaVCS}, nil},
		{"ticket closed", triggerkit.Request{Event: trackerkit.EventTicketClosed, Via: triggerkit.ViaTracker}, native("github", "issues.closed", nil)},
		{"ticket closed via vcs", triggerkit.Request{Event: trackerkit.EventTicketClosed, Via: triggerkit.ViaVCS}, nil},
		{"native ready_for_review", triggerkit.Request{Event: "pull_request.ready_for_review", Via: triggerkit.ViaVCS}, native("github", "pull_request.ready_for_review", nil)},
		{"native review_requested", triggerkit.Request{Event: "pull_request.review_requested", Filters: map[string]string{"requested_reviewer": "me"}, Via: triggerkit.ViaVCS},
			native("github", "pull_request.review_requested", map[string]string{"requested_reviewer": "me"})},
		{"native job", triggerkit.Request{Event: "workflow_job.failed", Filters: map[string]string{"job_name": "test"}, Via: triggerkit.ViaVCS},
			native("github", "workflow_job.failed", map[string]string{"job_name": "test"})},
		{"native issues on tracker", triggerkit.Request{Event: "issues.opened", Via: triggerkit.ViaTracker}, native("github", "issues.opened", nil)},
		{"native issues on vcs", triggerkit.Request{Event: "issues.opened", Via: triggerkit.ViaVCS}, nil},
		{"not a GitHub event", triggerkit.Request{Event: core.EventRunFinished, Via: triggerkit.ViaVCS}, nil},
	})
}

// The GitHub mapper serves both sides of GitHub: the issues tracker and the pull-request VCS.
func TestTriggerMapperIsRegisteredForTrackerAndVCS(t *testing.T) {
	for _, adapter := range []string{trackerAdapter, vcsAdapter} {
		triggerMapper(t, adapter)
	}
}
