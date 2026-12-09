package air

import (
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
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
	Event   string            // workflow event: core kind (pr.opened) or a native Air event name
	Spec    core.NodeSpec     // the node, for its Filters
	Via     string            // "tracker" or "vcs": which binding of the environment led here
	Tracker trackerkit.Config // the environment's tracker (zero when none)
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
	vcs.EventPROpened:   "pull_request.opened",
	vcs.EventPRPush:     "pull_request.synchronize",
	vcs.EventPRReviewed: "pull_request_review.submitted",
	vcs.EventPRMerged:   "pull_request.merged",
	vcs.EventCIUpdated:  "workflow_run.failed",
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
		case trackerkit.EventLabelAdded:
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
	case trackerkit.EventLabelAdded:
		if f["tag"] == "" && req.Spec.Filters["label"] != "" {
			f["tag"] = req.Spec.Filters["label"]
		}
		return event("youtrack", "issueUpdated", f), true
	case "issueCreated":
		return event("youtrack", "issueCreated", f), true
	}
	return nil, false
}

// nodeTriggers compiles the start triggers of one node in one environment. An event with no Air
// trigger comes back as a plan note: the reconcile automation serves it.
func (s *Surface) nodeTriggers(def core.Definition, envName, nodeName, autoName string, node core.NodeSpec) ([]Trigger, []core.PlanItem, error) {
	keys, err := triggerkit.OfNode(node)
	if err != nil {
		return nil, nil, fmt.Errorf("node %q: %w", nodeName, err)
	}
	var out []Trigger
	var notes []core.PlanItem
	webhook := keys.Webhook != ""
	for _, ev := range node.On {
		switch ev {
		case triggerkit.EventWebhook:
			webhook = true
			continue
		case core.EventScheduleTick:
			continue // served by the node's schedule
		}
		trigs, ok := s.mapEvent(def, envName, node, ev)
		if !ok {
			notes = append(notes, core.PlanItem{Action: "noop", Kind: "trigger", Name: autoName,
				Detail: fmt.Sprintf("event %q has no Air trigger: the reconcile automation serves it", ev)})
			continue
		}
		out = append(out, trigs...)
	}
	if keys.Schedule != "" {
		t, err := scheduled(keys.Schedule, keys.Timezone)
		if err != nil {
			return nil, nil, fmt.Errorf("node %q: %w", nodeName, err)
		}
		out = append(out, t)
	}
	if webhook {
		out = append(out, Trigger{TriggerType: "WEBHOOK"})
	}
	return out, notes, nil
}

// scheduled builds a SCHEDULED trigger; Air accepts both 5-field cron and "interval: <m> <h> <d>" as-is.
func scheduled(schedule, tz string) (Trigger, error) {
	if _, err := triggerkit.ParseSchedule(schedule, tz); err != nil {
		return Trigger{}, err
	}
	if tz == "" {
		tz = "UTC"
	}
	return Trigger{TriggerType: "SCHEDULED", CronExpression: strings.TrimSpace(schedule), Timezone: tz}, nil
}

// chainTrigger fires when the upstream automation finishes.
func chainTrigger(upstreamID string) Trigger {
	return Trigger{TriggerType: "EVENT", Source: "automation", EventType: "automation.finished",
		Filters: map[string]string{"automation_id": upstreamID}}
}
