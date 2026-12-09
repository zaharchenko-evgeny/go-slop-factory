package triggerkit

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed node schedule (5-field UNIX cron or Air `interval:` grammar) evaluated in Location.
type Schedule struct {
	Expr     string
	Location *time.Location

	// UNIX cron bitmasks.
	minute, hour, dom, month, dow uint64
	domStar, dowStar              bool

	// Optional custom Next implementation, set by the interval grammar.
	nextFn func(time.Time) time.Time
}

// ParseSchedule parses a 5-field UNIX cron expression or an `interval:` line, in the named IANA
// timezone (UTC when empty).
func ParseSchedule(expr, timezone string) (*Schedule, error) {
	loc := time.UTC
	if timezone != "" {
		l, err := time.LoadLocation(timezone)
		if err != nil {
			return nil, fmt.Errorf("schedule %q: invalid timezone %q: %w", expr, timezone, err)
		}
		loc = l
	}
	trimmed := strings.TrimSpace(expr)
	if strings.HasPrefix(trimmed, "interval:") {
		s, err := parseInterval(trimmed, loc)
		if err != nil {
			return nil, fmt.Errorf("schedule %q: %w", expr, err)
		}
		return s, nil
	}
	s := &Schedule{Expr: trimmed, Location: loc}
	if err := s.parseCron(strings.Fields(s.Expr)); err != nil {
		return nil, fmt.Errorf("schedule %q: %w", expr, err)
	}
	return s, nil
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
	if s == nil {
		return time.Time{}
	}
	loc := s.Location
	if loc == nil {
		loc = time.UTC
	}
	if s.nextFn != nil {
		return s.nextFn(after.In(loc))
	}
	t := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	return s.nextCronAt(t, loc)
}

func (s *Schedule) nextCronAt(t time.Time, loc *time.Location) time.Time {
	limit := t.AddDate(5, 0, 0)
	for t.Before(limit) {
		if s.month&(1<<uint(t.Month())) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.matchDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if s.hour&(1<<uint(t.Hour())) == 0 {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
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
