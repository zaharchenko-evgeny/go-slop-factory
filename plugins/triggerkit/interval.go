package triggerkit

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type intervalSpec struct {
	kind   string // "minute", "hour", "day"
	step   int
	minute int
	hour   int
}

// parseInterval parses Air's "interval: <minute> <hour> <day>" syntax; expr starts with "interval:".
func parseInterval(expr string, loc *time.Location) (*Schedule, error) {
	rest := strings.TrimSpace(strings.TrimPrefix(expr, "interval:"))
	fields := strings.Fields(rest)
	if len(fields) != 3 {
		return nil, fmt.Errorf("interval requires 3 fields (minute hour day), got %d", len(fields))
	}
	spec, err := parseIntervalFields(fields[0], fields[1], fields[2])
	if err != nil {
		return nil, err
	}
	return &Schedule{Expr: expr, Location: loc, nextFn: func(after time.Time) time.Time {
		return nextInterval(spec, after, loc)
	}}, nil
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
