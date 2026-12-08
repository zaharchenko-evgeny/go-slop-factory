package air

import (
	"fmt"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Trigger is one entry of an Air automation's triggers[] (SCHEDULED, WEBHOOK or EVENT).
type Trigger struct {
	TriggerType    string            `json:"triggerType"`
	CronExpression string            `json:"cronExpression,omitempty"`
	Timezone       string            `json:"timezone,omitempty"`
	Source         string            `json:"source,omitempty"`
	EventType      string            `json:"eventType,omitempty"`
	Filters        map[string]string `json:"filters,omitempty"`
}

// TriggerRequest is one workflow event of one node, as seen by a mapper.
type TriggerRequest struct {
	Event   string             // workflow event: core kind (pr.opened) or a native Air event name
	Node    string             // node name
	Spec    core.NodeSpec      // the node, for its Filters
	Via     string             // "tracker" or "vcs": which binding of the environment led here
	Tracker core.TrackerConfig // the environment's tracker (zero when none)
}

// TriggerMapper turns one workflow event into Air EVENT triggers; ok=false means "not mine".
type TriggerMapper func(req TriggerRequest) (triggers []Trigger, ok bool)

// TriggerMapperSlot is the registry slot of trigger mappers, keyed by adapter ("github", "youtrack", ...).
const TriggerMapperSlot = "air.trigger.mapper"

// RegisterTriggerMapper registers fn for tracker or VCS adapter.
func RegisterTriggerMapper(r *core.Registry, adapter string, fn TriggerMapper) {
	core.ProvideSlot(r, TriggerMapperSlot, adapter, fn)
}

func registerBuiltinMappers(r *core.Registry) {
	RegisterTriggerMapper(r, "github", vcsMapper("github"))
	RegisterTriggerMapper(r, "gitlab", vcsMapper("gitlab"))
	RegisterTriggerMapper(r, "youtrack", youtrackMapper)
	RegisterTriggerMapper(r, "jira", jiraMapper)
}

// pick copies the node filters Air understands for a source.
func pick(node core.NodeSpec, allowed ...string) map[string]string {
	out := map[string]string{}
	for _, k := range allowed {
		if v := node.Filters[k]; v != "" {
			out[k] = v
		}
	}
	return out
}

func event(source, eventType string, filters map[string]string) []Trigger {
	if len(filters) == 0 {
		filters = nil
	}
	return []Trigger{{TriggerType: "EVENT", Source: source, EventType: eventType, Filters: filters}}
}

var vcsFilters = []string{"is_pr_draft", "label", "review_state", "reviewer", "pr_author", "requested_reviewer", "workflow_name", "job_name"}

var vcsEvents = map[string]string{
	core.EventPROpened:   "pull_request.opened",
	core.EventPRPush:     "pull_request.synchronize",
	core.EventPRReviewed: "pull_request_review.submitted",
	core.EventPRMerged:   "pull_request.merged",
	core.EventCIUpdated:  "workflow_run.failed",
}

// nativeVCSPrefixes are Air's own GitHub/GitLab event families, passed through as-is.
var nativeVCSPrefixes = []string{"pull_request.", "pull_request_review.", "workflow_run.", "workflow_job.", "issues.", "issue_comment."}

func vcsMapper(source string) TriggerMapper {
	return func(req TriggerRequest) ([]Trigger, bool) {
		f := pick(req.Spec, vcsFilters...)
		if t, ok := vcsEvents[req.Event]; ok {
			return event(source, t, f), true
		}
		switch req.Event {
		case core.EventLabelAdded:
			if req.Via == "tracker" {
				return event(source, "issues.labeled", f), true
			}
			return event(source, "pull_request.labeled", f), true
		case core.EventStageChanged:
			if req.Via != "tracker" {
				return nil, false // stages live in the tracker; a GitHub VCS under another tracker sees none
			}
			if f["label"] == "" && req.Tracker.LabelPrefix != "" {
				f["label"] = req.Tracker.LabelPrefix // substring match: any stage label
			}
			return event(source, "issues.labeled", f), true
		}
		for _, p := range nativeVCSPrefixes {
			if strings.HasPrefix(req.Event, p) {
				if strings.HasPrefix(p, "issues") && req.Via != "tracker" {
					return nil, false
				}
				return event(source, req.Event, f), true
			}
		}
		return nil, false
	}
}

var youtrackFilters = []string{"state", "tag", "assignee", "projectShortName", "summary", "summaryMatch", "tagsAll", "tagsAny", "tagsNone"}

func youtrackMapper(req TriggerRequest) ([]Trigger, bool) {
	f := pick(req.Spec, youtrackFilters...)
	if f["projectShortName"] == "" && req.Tracker.Project != "" {
		f["projectShortName"] = req.Tracker.Project
	}
	switch req.Event {
	case core.EventStageChanged, core.EventManual, "issueUpdated":
		return event("youtrack", "issueUpdated", f), true
	case core.EventLabelAdded:
		if f["tag"] == "" && req.Spec.Filters["label"] != "" {
			f["tag"] = req.Spec.Filters["label"]
		}
		return event("youtrack", "issueUpdated", f), true
	case "issueCreated":
		return event("youtrack", "issueCreated", f), true
	}
	return nil, false
}

func jiraMapper(req TriggerRequest) ([]Trigger, bool) {
	f := pick(req.Spec, "label")
	switch req.Event {
	case core.EventStageChanged, core.EventLabelAdded, "jira:issue_updated":
		return event("jira", "jira:issue_updated", f), true
	case "jira:issue_created":
		return event("jira", "jira:issue_created", f), true
	}
	return nil, false
}

// scheduled builds a SCHEDULED trigger from a 5-field cron or the "interval:<duration>" dialect.
func scheduled(schedule, tz string) (Trigger, error) {
	if tz == "" {
		tz = "UTC"
	}
	cron := strings.TrimSpace(schedule)
	if rest, ok := strings.CutPrefix(cron, "interval:"); ok {
		var err error
		if cron, err = intervalCron(strings.TrimSpace(rest)); err != nil {
			return Trigger{}, err
		}
	} else if len(strings.Fields(cron)) != 5 {
		return Trigger{}, fmt.Errorf("schedule %q: want a 5-field cron or interval:<duration>", schedule)
	}
	return Trigger{TriggerType: "SCHEDULED", CronExpression: cron, Timezone: tz}, nil
}

// intervalCron maps an interval onto cron: whole minutes dividing an hour, or whole hours dividing a day.
func intervalCron(s string) (string, error) {
	d, err := time.ParseDuration(s)
	switch {
	case err != nil:
		return "", fmt.Errorf("interval %q: %w", s, err)
	case d >= time.Minute && d < time.Hour && d%time.Minute == 0 && 60%int(d/time.Minute) == 0:
		return fmt.Sprintf("*/%d * * * *", int(d/time.Minute)), nil
	case d == 24*time.Hour:
		return "0 0 * * *", nil
	case d >= time.Hour && d < 24*time.Hour && d%time.Hour == 0 && 24%int(d/time.Hour) == 0:
		return fmt.Sprintf("0 */%d * * *", int(d/time.Hour)), nil
	}
	return "", fmt.Errorf("interval %q has no cron form: use minutes dividing 60 or hours dividing 24", s)
}

// chainTrigger fires when the upstream automation finishes.
func chainTrigger(upstreamID string) Trigger {
	return Trigger{TriggerType: "EVENT", Source: "automation", EventType: "automation.finished",
		Filters: map[string]string{"automation_id": upstreamID}}
}
