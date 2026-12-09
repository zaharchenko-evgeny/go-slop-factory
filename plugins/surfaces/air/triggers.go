package air

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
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
	Node    string            // node name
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

func jiraMapper(req TriggerRequest) ([]Trigger, bool) {
	f := pick(req.Spec, "label")
	switch req.Event {
	case core.EventStageChanged, trackerkit.EventLabelAdded, "jira:issue_updated":
		return event("jira", "jira:issue_updated", f), true
	case "jira:issue_created":
		return event("jira", "jira:issue_created", f), true
	}
	return nil, false
}

// scheduled builds a SCHEDULED trigger; Air accepts both 5-field cron and "interval: <m> <h> <d>" as-is.
func scheduled(reg *core.Registry, schedule, tz string) (Trigger, error) {
	if _, err := core.ParseSchedule(reg, schedule, tz); err != nil {
		return Trigger{}, err
	}
	if tz == "" {
		tz = "UTC"
	}
	return Trigger{TriggerType: "SCHEDULED", CronExpression: strings.TrimSpace(schedule), Timezone: tz}, nil
}

type intervalSpec struct {
	kind   string // "minute", "hour", "day"
	step   int
	minute int
	hour   int
}

// parseIntervalSchedule implements core.ScheduleParser for Air's "interval: <m> <h> <d>" syntax.
func parseIntervalSchedule(expr string, loc *time.Location) (*core.Schedule, error) {
	if !strings.HasPrefix(expr, "interval:") {
		return nil, nil
	}
	rest := strings.TrimSpace(strings.TrimPrefix(expr, "interval:"))
	fields := strings.Fields(rest)
	if len(fields) != 3 {
		return nil, fmt.Errorf("interval requires 3 fields (minute hour day), got %d", len(fields))
	}
	spec, err := parseIntervalFields(fields[0], fields[1], fields[2])
	if err != nil {
		return nil, err
	}
	return core.NewSchedule(expr, loc, func(after time.Time) time.Time {
		return nextInterval(spec, after, loc)
	}), nil
}

func parseIntervalFields(mStr, hStr, dStr string) (intervalSpec, error) {
	parseInt := func(s string, lo, hi int, name string) (int, error) {
		v, err := strconv.Atoi(s)
		if err != nil || v < lo || v > hi {
			return 0, fmt.Errorf("interval %s %q out of bounds [%d,%d]", name, s, lo, hi)
		}
		return v, nil
	}
	parseStep := func(s string, name string) (int, bool, error) {
		if !strings.HasPrefix(s, "*/") {
			return 0, false, nil
		}
		n, err := strconv.Atoi(strings.TrimPrefix(s, "*/"))
		if err != nil || n < 1 {
			return 0, true, fmt.Errorf("interval invalid %s step %q", name, s)
		}
		return n, true, nil
	}
	if step, isStep, err := parseStep(mStr, "minute"); err != nil {
		return intervalSpec{}, err
	} else if isStep {
		if hStr != "*" || dStr != "*" {
			return intervalSpec{}, fmt.Errorf("interval with minute step requires '* *' for hour and day")
		}
		return intervalSpec{kind: "minute", step: step}, nil
	}
	m, err := parseInt(mStr, 0, 59, "minute")
	if err != nil {
		return intervalSpec{}, err
	}
	if step, isStep, err := parseStep(hStr, "hour"); err != nil {
		return intervalSpec{}, err
	} else if isStep {
		if dStr != "*" {
			return intervalSpec{}, fmt.Errorf("interval with hour step requires '*' for day")
		}
		return intervalSpec{kind: "hour", step: step, minute: m}, nil
	}
	h, err := parseInt(hStr, 0, 23, "hour")
	if err != nil {
		return intervalSpec{}, err
	}
	if step, isStep, err := parseStep(dStr, "day"); err != nil {
		return intervalSpec{}, err
	} else if isStep {
		return intervalSpec{kind: "day", step: step, minute: m, hour: h}, nil
	}
	return intervalSpec{}, fmt.Errorf("interval requires one */step field (e.g. 'interval: 30 */6 *')")
}

func nextInterval(spec intervalSpec, after time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	t := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	switch spec.kind {
	case "minute":
		for range 24 * 60 {
			if (t.Hour()*60+t.Minute())%spec.step == 0 {
				return t
			}
			t = t.Add(time.Minute)
		}
	case "hour":
		cur := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), spec.minute, 0, 0, loc)
		if !cur.After(after) {
			cur = cur.Add(time.Hour)
		}
		for range 366 * 24 {
			if cur.Hour()%spec.step == 0 && cur.Minute() == spec.minute {
				return cur
			}
			cur = time.Date(cur.Year(), cur.Month(), cur.Day(), cur.Hour()+1, spec.minute, 0, 0, loc)
		}
	case "day":
		y, mo, d := t.Date()
		for i := 0; i < 366*5; i++ {
			dayDate := time.Date(y, mo, d+i, 0, 0, 0, 0, time.UTC)
			epochDay := dayDate.Unix() / 86400
			if epochDay%int64(spec.step) != 0 {
				continue
			}
			cand := time.Date(dayDate.Year(), dayDate.Month(), dayDate.Day(), spec.hour, spec.minute, 0, 0, loc)
			if cand.After(after) && cand.Hour() == spec.hour && cand.Minute() == spec.minute {
				return cand
			}
		}
	}
	return time.Time{}
}

// chainTrigger fires when the upstream automation finishes.
func chainTrigger(upstreamID string) Trigger {
	return Trigger{TriggerType: "EVENT", Source: "automation", EventType: "automation.finished",
		Filters: map[string]string{"automation_id": upstreamID}}
}
