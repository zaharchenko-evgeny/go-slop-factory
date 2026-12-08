package core

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed node schedule: either a 5-field UNIX cron expression or Air's
// "interval: <minute> <hour> <day>" dialect, evaluated in Location.
type Schedule struct {
	Expr     string
	Location *time.Location

	// UNIX cron bitmasks.
	minute, hour, dom, month, dow uint64
	domStar, dowStar              bool

	// Air interval dialect: every n units (0=minute, 1=hour, 2=day) at the fixed fields before it.
	interval      bool
	unit, n       int
	atMin, atHour int
}

// ParseSchedule parses a 5-field UNIX cron or Air "interval: <minute> <hour> <day>" expression
// in the named IANA timezone (UTC when empty).
func ParseSchedule(expr, timezone string) (*Schedule, error) {
	loc := time.UTC
	if timezone != "" {
		l, err := time.LoadLocation(timezone)
		if err != nil {
			return nil, fmt.Errorf("schedule %q: invalid timezone %q: %w", expr, timezone, err)
		}
		loc = l
	}
	s := &Schedule{Expr: strings.TrimSpace(expr), Location: loc}
	var err error
	if rest, ok := strings.CutPrefix(s.Expr, "interval:"); ok {
		err = s.parseInterval(strings.Fields(rest))
	} else {
		err = s.parseCron(strings.Fields(s.Expr))
	}
	if err != nil {
		return nil, fmt.Errorf("schedule %q: %w", expr, err)
	}
	return s, nil
}

// parseInterval parses "<minute> <hour> <day>": exactly one field is */n (n >= 1),
// earlier fields are concrete integers, and later fields are *.
func (s *Schedule) parseInterval(f []string) error {
	if len(f) != 3 {
		return fmt.Errorf("interval needs 3 fields (minute hour day), got %d", len(f))
	}
	s.interval, s.unit = true, -1
	limits := []int{59, 23}
	fixed := []*int{&s.atMin, &s.atHour}
	for i, v := range f {
		switch {
		case s.unit >= 0:
			if v != "*" {
				return fmt.Errorf("interval field %d must be * after the */n field, got %q", i+1, v)
			}
		case strings.HasPrefix(v, "*/"):
			n, err := strconv.Atoi(v[2:])
			if err != nil || n < 1 {
				return fmt.Errorf("interval step %q must be */n with n >= 1", v)
			}
			s.unit, s.n = i, n
		case i < 2:
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > limits[i] {
				return fmt.Errorf("interval field %d must be an integer 0-%d before the */n field, got %q", i+1, limits[i], v)
			}
			*fixed[i] = n
		default:
			return fmt.Errorf("interval needs one */n field, got %q", strings.Join(f, " "))
		}
	}
	if s.unit < 0 {
		return fmt.Errorf("interval needs one */n field, got %q", strings.Join(f, " "))
	}
	return nil
}

func (s *Schedule) parseCron(f []string) error {
	if len(f) != 5 {
		return fmt.Errorf("cron needs 5 fields, got %d", len(f))
	}
	var err error
	if s.minute, err = parseCronField(f[0], 0, 59, false); err != nil {
		return fmt.Errorf("minute: %w", err)
	}
	if s.hour, err = parseCronField(f[1], 0, 23, false); err != nil {
		return fmt.Errorf("hour: %w", err)
	}
	if s.dom, err = parseCronField(f[2], 1, 31, false); err != nil {
		return fmt.Errorf("day-of-month: %w", err)
	}
	if s.month, err = parseCronField(f[3], 1, 12, false); err != nil {
		return fmt.Errorf("month: %w", err)
	}
	if s.dow, err = parseCronField(f[4], 0, 7, true); err != nil {
		return fmt.Errorf("day-of-week: %w", err)
	}
	s.domStar = f[2] == "*"
	s.dowStar = f[4] == "*"
	return nil
}

func parseCronField(spec string, minV, maxV int, sunday7 bool) (uint64, error) {
	var mask uint64
	for _, part := range strings.Split(spec, ",") {
		if part == "" {
			return 0, fmt.Errorf("empty list item in %q", spec)
		}
		rng, stepStr, hasStep := strings.Cut(part, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepStr)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("invalid step %q", stepStr)
			}
			step = n
		}
		var lo, hi int
		switch {
		case rng == "*":
			lo, hi = minV, maxV
			if sunday7 {
				hi = 6
			}
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			var err error
			if lo, err = strconv.Atoi(a); err != nil {
				return 0, fmt.Errorf("invalid range start %q", a)
			}
			if hi, err = strconv.Atoi(b); err != nil {
				return 0, fmt.Errorf("invalid range end %q", b)
			}
			if lo < minV || hi > maxV || lo > hi {
				return 0, fmt.Errorf("range %d-%d out of bounds [%d,%d]", lo, hi, minV, maxV)
			}
		default:
			if hasStep {
				return 0, fmt.Errorf("step %q requires * or range", part)
			}
			n, err := strconv.Atoi(rng)
			if err != nil || n < minV || n > maxV {
				return 0, fmt.Errorf("value %q out of bounds [%d,%d]", rng, minV, maxV)
			}
			lo, hi = n, n
		}
		for v := lo; v <= hi; v += step {
			bit := v
			if sunday7 && bit == 7 {
				bit = 0
			}
			mask |= 1 << uint(bit)
		}
	}
	return mask, nil
}

// Next returns the first firing time strictly after t, in s.Location (zero time if impossible).
func (s *Schedule) Next(after time.Time) time.Time {
	t := after.In(s.Location).Truncate(time.Minute).Add(time.Minute)
	if s.interval {
		return s.nextInterval(t)
	}
	return s.nextCron(t)
}

func (s *Schedule) nextInterval(t time.Time) time.Time {
	epoch := time.Date(1970, 1, 1, 0, 0, 0, 0, s.Location)
	switch s.unit {
	case 0: // every n minutes
		mins := int(t.Sub(epoch) / time.Minute)
		if rem := mins % s.n; rem != 0 {
			mins += s.n - rem
		}
		return epoch.Add(time.Duration(mins) * time.Minute)
	case 1: // every n hours at s.atMin
		cand := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), s.atMin, 0, 0, s.Location)
		if cand.Before(t) {
			cand = cand.Add(time.Hour)
		}
		hours := int(cand.Sub(epoch) / time.Hour)
		if rem := hours % s.n; rem != 0 {
			cand = cand.Add(time.Duration(s.n-rem) * time.Hour)
		}
		return time.Date(cand.Year(), cand.Month(), cand.Day(), cand.Hour(), s.atMin, 0, 0, s.Location)
	default: // every n days at s.atHour:s.atMin
		cand := time.Date(t.Year(), t.Month(), t.Day(), s.atHour, s.atMin, 0, 0, s.Location)
		if cand.Before(t) {
			cand = cand.AddDate(0, 0, 1)
		}
		days := int(cand.Sub(epoch) / (24 * time.Hour))
		if rem := days % s.n; rem != 0 {
			cand = cand.AddDate(0, 0, s.n-rem)
		}
		return time.Date(cand.Year(), cand.Month(), cand.Day(), s.atHour, s.atMin, 0, 0, s.Location)
	}
}

func (s *Schedule) nextCron(t time.Time) time.Time {
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		if s.month&(1<<uint(t.Month())) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, s.Location)
			continue
		}
		if !s.matchDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, s.Location)
			continue
		}
		if s.hour&(1<<uint(t.Hour())) == 0 {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, s.Location)
			continue
		}
		if s.minute&(1<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

func (s *Schedule) matchDay(t time.Time) bool {
	domMatch := s.dom&(1<<uint(t.Day())) != 0
	dowMatch := s.dow&(1<<uint(t.Weekday())) != 0
	if s.domStar && s.dowStar {
		return true
	}
	if s.domStar {
		return dowMatch
	}
	if s.dowStar {
		return domMatch
	}
	return domMatch || dowMatch
}

// MatchFilters evaluates Air-compatible node filters against ev.Data and fresh Facts.
// Empty filters always match.
func MatchFilters(filters map[string]string, ev Event, facts Facts) bool {
	for k, want := range filters {
		if want == "" {
			continue
		}
		if !matchOneFilter(k, want, ev, facts) {
			return false
		}
	}
	return true
}

func factString(v any) string {
	s, _ := v.(string)
	return s
}

func factStrings(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			} else if item != nil {
				out = append(out, fmt.Sprint(item))
			}
		}
		return out
	}
	return nil
}

func matchOneFilter(key, want string, ev Event, facts Facts) bool {
	raw, hasRaw := ev.Data[key]
	rawStr := ""
	if hasRaw && raw != nil {
		rawStr = fmt.Sprint(raw)
	}
	labels := factStrings(facts.Task.Data["labels"])
	switch key {
	case "label", "tag":
		if hasRaw {
			if rawStr == want {
				return true
			}
			for _, s := range factStrings(raw) {
				if s == want {
					return true
				}
			}
		}
		for _, s := range labels {
			if s == want {
				return true
			}
		}
		return false
	case "state":
		if hasRaw {
			return strings.EqualFold(rawStr, want)
		}
		return strings.EqualFold(facts.Task.Stage, want) || strings.EqualFold(factString(facts.Task.Data["state"]), want)
	case "assignee":
		if hasRaw {
			return strings.EqualFold(rawStr, want)
		}
		return strings.EqualFold(factString(facts.Task.Data["assignee"]), want)
	case "reviewer", "pr_author", "requested_reviewer", "review_state":
		if hasRaw {
			return strings.EqualFold(rawStr, want)
		}
		if key == "pr_author" {
			if author, ok := lookupFactPath(nil, "pr.author", facts, ev); ok {
				return strings.EqualFold(factString(author), want)
			}
		}
		return false
	case "workflow_name", "job_name":
		return hasRaw && strings.Contains(strings.ToLower(rawStr), strings.ToLower(want))
	case "is_pr_draft":
		return hasRaw && strings.EqualFold(rawStr, want)
	case "tagsAll":
		return matchTagList(labels, want, "all")
	case "tagsAny":
		return matchTagList(labels, want, "any")
	case "tagsNone":
		return matchTagList(labels, want, "none")
	default:
		return hasRaw && rawStr == want
	}
}

func matchTagList(have []string, csv, mode string) bool {
	set := make(map[string]bool, len(have))
	for _, s := range have {
		set[strings.ToLower(strings.TrimSpace(s))] = true
	}
	var wants []string
	for _, part := range strings.Split(csv, ",") {
		if t := strings.ToLower(strings.TrimSpace(part)); t != "" {
			wants = append(wants, t)
		}
	}
	switch mode {
	case "all":
		for _, w := range wants {
			if !set[w] {
				return false
			}
		}
		return true
	case "any":
		for _, w := range wants {
			if set[w] {
				return true
			}
		}
		return false
	case "none":
		for _, w := range wants {
			if set[w] {
				return false
			}
		}
		return true
	}
	return false
}

// ParseWebhookEvent builds a core.Event from a webhook delivery, lifting optional task_id,
// tracker, and environment keys when payload is a JSON object.
func ParseWebhookEvent(name string, payload any, key string, at time.Time) Event {
	ev := Event{
		Key:  key,
		Kind: EventWebhook,
		Data: map[string]any{"webhook": name, "payload": payload},
		At:   at,
	}
	if obj, ok := payload.(map[string]any); ok {
		if id, ok := obj["task_id"].(string); ok && id != "" {
			ev.Task.ID = id
		}
		if tr, ok := obj["tracker"].(string); ok && tr != "" {
			ev.Task.Tracker = tr
		}
		if env, ok := obj["environment"].(string); ok && env != "" {
			ev.Environment = env
		}
	}
	return ev
}

// NodeProbeEvents builds the synthetic wake events that cover every trigger declared on nodeName
// (on events, schedule, webhook, and after chains). Used by `factory begin` to check eligibility.
func NodeProbeEvents(def Definition, envName string, ref TaskRef, stage, nodeName string) []Event {
	node, ok := def.Workflow.Nodes[nodeName]
	if !ok {
		return nil
	}
	var out []Event
	add := func(kind, suffix string, data map[string]any) {
		if data == nil {
			data = map[string]any{}
		}
		if stage != "" {
			data["stage"] = stage
		}
		out = append(out, Event{
			Key:         EffectKey("probe", kind, envName, ref.String(), nodeName, suffix),
			Kind:        kind,
			Environment: envName,
			Task:        ref,
			Data:        data,
		})
	}
	for _, kind := range node.On {
		data := map[string]any{}
		for k, v := range node.Filters {
			data[k] = v
		}
		add(kind, kind, data)
	}
	if node.Schedule != "" {
		add(EventScheduleTick, "schedule", map[string]any{"node": nodeName, "schedule": node.Schedule})
	}
	if node.Webhook != "" {
		add(EventWebhook, "webhook", map[string]any{"webhook": node.Webhook})
	}
	for _, prev := range node.After {
		add(EventRunFinished, "after:"+prev, map[string]any{"node": prev, "outcome": "done"})
	}
	if len(out) == 0 {
		add(EventStageChanged, "default", nil)
	}
	return out
}
