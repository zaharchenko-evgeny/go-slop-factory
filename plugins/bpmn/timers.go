package bpmn

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
)

// repeats is the ISO 8601 form of a cycle: how often, and the time between.
var repeats = regexp.MustCompile(`^R(\d*)/(.+)$`)

// timing is what a timer event says. Date and every are CEL expressions; one of them is set.
type timing struct {
	date  string
	every string // minutes as a double
	again bool   // it comes more than once
	times int    // at most, 0 without a limit
}

// readTimer reads the date, the duration or the cycle of e. Each is a literal or a CEL expression on the
// task, such as state.due.
func readTimer(e *element) (timing, error) {
	var out timing
	if d, ok := e.timer.child("timeDate"); ok {
		text, err := condition(d.Text)
		if err != nil {
			return out, fmt.Errorf("%s: %w", e, err)
		}
		if text == "" || text[0] >= '0' && text[0] <= '9' {
			if _, err := processkit.ParseDate(text); err != nil {
				return out, fmt.Errorf("%s: %w", e, err)
			}
			text = strconv.Quote(text)
		}
		out.date = fmt.Sprintf("reached(%s)", text)
		return out, nil
	}
	d, _ := e.timer.child("timeDuration")
	if c, ok := e.timer.child("timeCycle"); ok {
		m := repeats.FindStringSubmatch(strings.TrimSpace(c.Text))
		if m == nil {
			return out, fmt.Errorf("%s needs a cycle such as R/PT1H or R3/P1D, not %q", e, strings.TrimSpace(c.Text))
		}
		d.Text, out.again = m[2], m[1] != "1"
		if m[1] != "" {
			var err error
			if out.times, err = strconv.Atoi(m[1]); err != nil || out.times == 0 {
				return out, fmt.Errorf("%s: %q repeats no times", e, strings.TrimSpace(c.Text))
			}
		}
	}
	text, err := condition(d.Text)
	switch {
	case err != nil:
		return out, fmt.Errorf("%s: %w", e, err)
	case strings.HasPrefix(text, "state.") || strings.HasPrefix(text, "task."):
		out.every = fmt.Sprintf("minutesOf(%s)", text)
	default:
		minutes, err := processkit.ParseMinutes(text)
		if err != nil {
			return out, fmt.Errorf("%s: %w", e, err)
		}
		out.every = fmt.Sprintf("%d.0", int(minutes))
	}
	return out, nil
}

// timeUp is true when the timer of e runs out. scope lists the stages in which its time runs, nil for the
// stage that the task is in.
func timeUp(e *element, scope []string) (string, error) {
	tm, err := readTimer(e)
	if err != nil || tm.date != "" {
		return tm.date, err
	}
	age := "stage_age_minutes"
	if scope != nil {
		age = fmt.Sprintf("minutesIn([%s])", quoted(scope))
	}
	if !tm.again || !e.passing {
		return fmt.Sprintf("%s >= %s", age, tm.every), nil
	}
	rounds := fmt.Sprintf("fired(%q)", processkit.StateKey(e.id))
	cond := fmt.Sprintf("%s >= %s * double(%s + 1)", age, tm.every, rounds)
	if tm.times > 0 {
		cond += fmt.Sprintf(" && %s < %d", rounds, tm.times)
	}
	return cond, nil
}

func quoted(stages []string) string {
	out := make([]string, len(stages))
	for i, s := range stages {
		out[i] = strconv.Quote(s)
	}
	return strings.Join(out, ", ")
}

// comesAgain reports whether an event that does not interrupt can come more than once in one visit: a
// message and a signal leave a label that the step takes away, and a cycle counts its rounds. Any other
// event stays true, so it counts once.
func comesAgain(e *element) bool {
	for _, p := range e.events() {
		switch p.event {
		case evMessage, evSignal:
		case evTimer:
			if tm, err := readTimer(p); err != nil || !tm.again {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// every is the time between the rounds of e in minutes, "" when it has no cycle that a number describes.
func every(e *element) string {
	for _, p := range e.events() {
		if p.event != evTimer {
			continue
		}
		if tm, err := readTimer(p); err == nil && tm.again {
			if _, err := strconv.ParseFloat(tm.every, 64); err == nil {
				return tm.every
			}
		}
	}
	return ""
}

// startSchedule is the schedule of a timer that starts the process: cron, `interval:` or an ISO 8601 cycle
// without an end that a schedule can express.
func startSchedule(e *element) (string, error) {
	c, ok := e.timer.child("timeCycle")
	if !ok {
		return "", fmt.Errorf("%s needs a cycle: five cron fields, `interval: ...` or R/PT1H", e)
	}
	text := strings.TrimSpace(c.Text)
	m := repeats.FindStringSubmatch(text)
	if m == nil {
		return text, nil
	}
	minutes, err := processkit.ParseMinutes(m[2])
	n := int(minutes)
	switch {
	case err != nil:
		return "", fmt.Errorf("%s: %w", e, err)
	case m[1] != "":
		return "", fmt.Errorf("%s: a schedule has no end, so %q cannot stop after %s times", e, text, m[1])
	case n < 60 && 60%n == 0:
		return fmt.Sprintf("interval: */%d * *", n), nil
	case n%60 == 0 && n < 24*60 && 24*60%n == 0:
		return fmt.Sprintf("interval: 0 */%d *", n/60), nil
	case n%(24*60) == 0:
		return fmt.Sprintf("interval: 0 0 */%d", n/(24*60)), nil
	}
	return "", fmt.Errorf("%s: no schedule repeats every %s: use a part of an hour or a day, whole days, or five cron fields", e, m[2])
}

func cycleOf(e *element) string {
	c, _ := e.timer.child("timeCycle")
	return strings.TrimSpace(c.Text)
}

// dated reports whether the timer waits for a date, which does not depend on when the waiting began.
func dated(e *element) bool {
	_, ok := e.timer.child("timeDate")
	return ok
}
