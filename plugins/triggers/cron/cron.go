// Package cron emits schedule.tick events for workflow nodes that declare a schedule.
package cron

import (
	"context"
	_ "embed"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

//go:embed doc.md
var docMD string

// Plugin registers the "cron" event source.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "trigger-cron" }

func (plugin) Register(r *core.Registry) error {
	core.RegisterEventSource(r, "cron", func(def core.Definition, _ map[string]any) (core.EventSource, error) {
		return NewSource(def)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindEventSource, Name: "cron", ConfigPath: "workflow.yaml: nodes.<name>.schedule",
		Summary: "Emits schedule.tick for nodes with a cron or interval schedule.",
		Doc:     docMD,
	})
	return nil
}

// Schedule is a parsed node schedule: a 5-field UNIX cron line or an Air "interval:" line.
type Schedule struct {
	Expr     string
	Location *time.Location

	// UNIX cron: one bit per allowed value.
	minute, hour, dom, month, dow uint64
	domStar, dowStar              bool

	// Air interval: every n units (0 minute, 1 hour, 2 day) at the fixed minute/hour before it.
	interval      bool
	unit, n       int
	atMin, atHour int
}

// ParseSchedule parses expr in the IANA timezone (UTC when empty).
func ParseSchedule(expr, timezone string) (*Schedule, error) {
	loc := time.UTC
	if timezone != "" {
		l, err := time.LoadLocation(timezone)
		if err != nil {
			return nil, fmt.Errorf("schedule %q: invalid timezone %q: %w", expr, timezone, err)
		}
		loc = l
	}
	s := &Schedule{Expr: expr, Location: loc}
	var err error
	if rest, ok := strings.CutPrefix(strings.TrimSpace(expr), "interval:"); ok {
		err = s.parseInterval(strings.Fields(rest))
	} else {
		err = s.parseCron(strings.Fields(expr))
	}
	if err != nil {
		return nil, fmt.Errorf("schedule %q: %w", expr, err)
	}
	return s, nil
}

// parseInterval reads "<minute> <hour> <day>": one field is */n, earlier fields are integers, later ones are *.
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
			return fmt.Errorf("interval needs exactly one */n field")
		}
	}
	return nil
}

func (s *Schedule) parseCron(f []string) error {
	if len(f) != 5 {
		return fmt.Errorf("cron needs 5 fields (minute hour dom month dow), got %d", len(f))
	}
	var err error
	for i, p := range []struct {
		dst    *uint64
		lo, hi int
	}{{&s.minute, 0, 59}, {&s.hour, 0, 23}, {&s.dom, 1, 31}, {&s.month, 1, 12}, {&s.dow, 0, 7}} {
		if *p.dst, err = parseField(f[i], p.lo, p.hi); err != nil {
			return fmt.Errorf("field %d: %w", i+1, err)
		}
	}
	if s.dow&(1<<7) != 0 { // 7 is Sunday too
		s.dow = s.dow&^(1<<7) | 1
	}
	s.domStar, s.dowStar = strings.HasPrefix(f[2], "*"), strings.HasPrefix(f[4], "*")
	return nil
}

func parseField(field string, lo, hi int) (uint64, error) {
	var bits uint64
	for _, part := range strings.Split(field, ",") {
		rng, step := part, 1
		before, after, hasStep := strings.Cut(part, "/")
		if hasStep {
			n, err := strconv.Atoi(after)
			if err != nil || n < 1 {
				return 0, fmt.Errorf("invalid step in %q", part)
			}
			rng, step = before, n
		}
		a, b := lo, hi
		if rng != "*" {
			from, to, isRange := strings.Cut(rng, "-")
			var err1, err2 error
			a, err1 = strconv.Atoi(from)
			b, err2 = a, nil
			if isRange {
				b, err2 = strconv.Atoi(to)
			} else if hasStep {
				b = hi // "a/n" means a-hi/n
			}
			if err1 != nil || err2 != nil {
				return 0, fmt.Errorf("invalid value %q", part)
			}
		}
		if a < lo || b > hi || a > b {
			return 0, fmt.Errorf("%q out of range %d-%d", part, lo, hi)
		}
		for v := a; v <= b; v += step {
			bits |= 1 << uint(v)
		}
	}
	return bits, nil
}

// Next returns the first fire time strictly after after, or the zero time if none exists within 5 years.
func (s *Schedule) Next(after time.Time) time.Time {
	if s.interval {
		return s.nextInterval(after)
	}
	loc := s.Location
	t := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	end := t.AddDate(5, 0, 0)
	for t.Before(end) {
		var n time.Time
		switch {
		case s.month&(1<<uint(t.Month())) == 0:
			n = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
		case !s.dayMatches(t):
			n = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
		case s.hour&(1<<uint(t.Hour())) == 0:
			n = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
		case s.minute&(1<<uint(t.Minute())) == 0:
			n = t.Add(time.Minute)
		default:
			return t
		}
		if !n.After(t) { // ambiguous wall time during a DST fall-back resolved backwards
			n = t.Add(time.Minute)
		}
		t = n
	}
	return time.Time{}
}

func (s *Schedule) dayMatches(t time.Time) bool {
	domOK := s.dom&(1<<uint(t.Day())) != 0
	dowOK := s.dow&(1<<uint(t.Weekday())) != 0
	if s.domStar || s.dowStar {
		return domOK && dowOK
	}
	return domOK || dowOK
}

// nextInterval counts steps in wall-clock units from 1970-01-01 00:00 in the schedule's timezone.
func (s *Schedule) nextInterval(after time.Time) time.Time {
	c := after.In(s.Location)
	mins := time.Date(c.Year(), c.Month(), c.Day(), c.Hour(), c.Minute(), 0, 0, time.UTC).Unix() / 60
	units := mins / []int64{1, 60, 1440}[s.unit]
	for k := int(units)/s.n*s.n - s.n; ; k += s.n {
		var cand time.Time
		switch s.unit {
		case 0:
			cand = time.Date(1970, 1, 1, 0, k, 0, 0, s.Location)
		case 1:
			cand = time.Date(1970, 1, 1, k, s.atMin, 0, 0, s.Location)
		default:
			cand = time.Date(1970, 1, 1+k, s.atHour, s.atMin, 0, 0, s.Location)
		}
		if cand.After(after) {
			return cand
		}
	}
}

type entry struct {
	node, env string
	sched     *Schedule
}

// Source emits one schedule.tick per scheduled node and environment at each fire time.
type Source struct {
	entries []entry
	// Now and Wait are the clock; tests replace them. Wait blocks until the wall time until or ctx ends.
	Now  func() time.Time
	Wait func(ctx context.Context, until time.Time) error
}

// NewSource parses the schedule of every non-human node in def.
func NewSource(def core.Definition) (*Source, error) {
	src := &Source{Now: time.Now, Wait: wait}
	for name, node := range def.Workflow.Nodes {
		if node.Schedule == "" || def.Factory.Agents[node.Agent].Harness == "human" {
			continue
		}
		sched, err := ParseSchedule(node.Schedule, node.Timezone)
		if err != nil {
			return nil, fmt.Errorf("node %q: %w", name, err)
		}
		envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
		if len(envs) == 0 {
			envs = []string{""}
		}
		for _, env := range envs {
			src.entries = append(src.entries, entry{node: name, env: env, sched: sched})
		}
	}
	sort.Slice(src.entries, func(i, j int) bool {
		a, b := src.entries[i], src.entries[j]
		return a.node < b.node || a.node == b.node && a.env < b.env
	})
	return src, nil
}

func (src *Source) Name() string { return "cron" }

// Run emits ticks until ctx ends. Ticks missed while emit was slow are delivered on catch-up.
func (src *Source) Run(ctx context.Context, emit func(core.Event)) error {
	cursor := src.Now()
	for {
		var fire time.Time
		for _, e := range src.entries {
			if n := e.sched.Next(cursor); !n.IsZero() && (fire.IsZero() || n.Before(fire)) {
				fire = n
			}
		}
		if fire.IsZero() {
			<-ctx.Done()
			return nil
		}
		if err := src.Wait(ctx, fire); err != nil || ctx.Err() != nil {
			return nil
		}
		for _, e := range src.entries {
			if e.sched.Next(cursor).Equal(fire) {
				emit(core.Event{
					Key:         core.EffectKey("cron", e.env, e.node, fire.UTC().Format(time.RFC3339)),
					Kind:        core.EventScheduleTick,
					Environment: e.env,
					Data:        map[string]any{"node": e.node, "schedule": e.sched.Expr},
					At:          fire,
				})
			}
		}
		cursor = fire
	}
}

func wait(ctx context.Context, until time.Time) error {
	t := time.NewTimer(time.Until(until))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
