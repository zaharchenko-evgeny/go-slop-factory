package cron

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func fires(t *testing.T, expr, tz, from string, want ...string) {
	t.Helper()
	s, err := ParseSchedule(expr, tz)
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

func TestUnixCron(t *testing.T) {
	// 2026-01-05 is a Monday.
	fires(t, "*/15 * * * *", "", "2026-01-05T10:07:30Z", "2026-01-05T10:15:00Z", "2026-01-05T10:30:00Z")
	fires(t, "0,30 9-17/4 * * 1-5", "", "2026-01-05T08:00:00Z",
		"2026-01-05T09:00:00Z", "2026-01-05T09:30:00Z", "2026-01-05T13:00:00Z", "2026-01-05T13:30:00Z",
		"2026-01-05T17:00:00Z", "2026-01-05T17:30:00Z", "2026-01-06T09:00:00Z")
	fires(t, "0 0 * * 7", "", "2026-01-05T00:00:00Z", "2026-01-11T00:00:00Z") // 7 is Sunday
	fires(t, "0 12 1 * 1", "", "2026-01-02T00:00:00Z", "2026-01-05T12:00:00Z", "2026-01-12T12:00:00Z")
	fires(t, "0 0 29 2 *", "", "2026-01-01T00:00:00Z", "2028-02-29T00:00:00Z")
	fires(t, "5 4 * 3-4,10 *", "", "2026-04-30T05:00:00Z", "2026-10-01T04:05:00Z")
	fires(t, "0 0 1 1 *", "", "2026-01-01T00:00:00Z", "2027-01-01T00:00:00Z") // strictly after

	s, _ := ParseSchedule("0 0 31 2 *", "")
	if got := s.Next(utc("2026-01-01T00:00:00Z")); !got.IsZero() {
		t.Fatalf("impossible date fired at %s", got)
	}
	for _, bad := range []string{"* * * *", "60 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "*/0 * * * *", "5-1 * * * *", "a * * * *"} {
		if _, err := ParseSchedule(bad, ""); err == nil {
			t.Errorf("ParseSchedule(%q) accepted", bad)
		}
	}
}

func TestAirInterval(t *testing.T) {
	fires(t, "interval: 30 */6 *", "", "2026-01-01T00:00:00Z", "2026-01-01T00:30:00Z", "2026-01-01T06:30:00Z", "2026-01-01T12:30:00Z")
	fires(t, "interval: */45 * *", "", "2026-01-01T00:00:00Z", "2026-01-01T00:45:00Z", "2026-01-01T01:30:00Z")
	// Days count from 1970-01-01: 2026-01-01 is day 20454, so the next multiple of 100 is 2026-02-16.
	fires(t, "interval: 1 12 */100", "", "2026-01-01T00:00:00Z", "2026-02-16T12:01:00Z", "2026-05-27T12:01:00Z")
	fires(t, "interval: 0 9 */1", "Europe/Berlin", "2026-01-01T00:00:00Z", "2026-01-01T08:00:00Z")

	for _, bad := range []string{
		"interval: */0 * *", "interval: * */2 *", "interval: */5 3 *", "interval: 5 6 7",
		"interval: 5 6 *", "interval: 60 */2 *", "interval: 1 24 */2", "interval: 1 2", "interval: */x * *",
	} {
		if _, err := ParseSchedule(bad, ""); err == nil {
			t.Errorf("ParseSchedule(%q) accepted", bad)
		}
	}
}

func TestTimezones(t *testing.T) {
	// Berlin enters summer time on 2026-03-29: 09:00 local is 08:00 UTC before and 07:00 UTC after.
	fires(t, "0 9 * * *", "Europe/Berlin", "2026-03-27T12:00:00Z", "2026-03-28T08:00:00Z", "2026-03-29T07:00:00Z")
	fires(t, "0 9 * * *", "", "2026-03-27T12:00:00Z", "2026-03-28T09:00:00Z", "2026-03-29T09:00:00Z")
	// 02:30 does not exist in Berlin on 2026-03-29, so that day is skipped.
	fires(t, "30 2 * * *", "Europe/Berlin", "2026-03-28T12:00:00Z", "2026-03-30T00:30:00Z")
	// Back to winter time on 2026-10-25.
	fires(t, "0 9 * * *", "Europe/Berlin", "2026-10-24T12:00:00Z", "2026-10-25T08:00:00Z")

	if _, err := ParseSchedule("0 9 * * *", "Mars/Olympus"); err == nil {
		t.Fatal("unknown timezone accepted")
	}
}

func TestRunEmitsTicksOnFakeClock(t *testing.T) {
	def := core.Definition{
		Factory: core.FactoryConfig{Agents: map[string]core.AgentSpec{"person": {Harness: "human"}}},
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{
			"nightly": {Agent: "bot", Environment: "prod", Schedule: "0 * * * *"},
			"halfway": {Agent: "bot", Environment: "prod", Schedule: "interval: 30 */1 *"},
			"manual":  {Agent: "person", Environment: "prod", Schedule: "* * * * *"},
			"idle":    {Agent: "bot", Environment: "prod"},
		}},
	}
	src, err := NewSource(def)
	if err != nil {
		t.Fatal(err)
	}
	now := utc("2026-01-01T00:10:00Z")
	src.Now = func() time.Time { return now }
	src.Wait = func(_ context.Context, until time.Time) error { now = until; return nil }

	ctx, cancel := context.WithCancel(context.Background())
	var got []core.Event
	err = src.Run(ctx, func(ev core.Event) {
		got = append(got, ev)
		if len(got) == 3 {
			cancel()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ node, at string }{
		{"halfway", "2026-01-01T00:30:00Z"}, {"nightly", "2026-01-01T01:00:00Z"}, {"halfway", "2026-01-01T01:30:00Z"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		ev := got[i]
		at := utc(w.at)
		if ev.Kind != core.EventScheduleTick || ev.Environment != "prod" || ev.Data["node"] != w.node || !ev.At.Equal(at) ||
			ev.Key != core.EffectKey("cron", "prod", w.node, w.at) || ev.Data["schedule"] != def.Workflow.Nodes[w.node].Schedule {
			t.Errorf("event %d = %+v, want node %s at %s", i, ev, w.node, w.at)
		}
	}
}

func TestRunWithoutSchedulesBlocksUntilCancel(t *testing.T) {
	src, err := NewSource(core.Definition{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := src.Run(ctx, func(core.Event) { t.Error("unexpected event") }); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("Run returned before ctx ended")
	}
}

func TestPluginRegistersSourceAndSkipsBadSchedule(t *testing.T) {
	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil {
		t.Fatal(err)
	}
	fn, ok := core.LookupEventSource(r, "cron")
	if !ok {
		t.Fatal("cron source not registered")
	}
	def := core.Definition{Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{
		"x":  {Schedule: "nope"},
		"ok": {Schedule: "0 * * * *"},
	}}}
	var logged []string
	defer func(prev func(string, ...any)) { logf = prev }(logf)
	logf = func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }
	es, err := fn(def, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	src := es.(*Source)
	if len(src.entries) != 1 || src.entries[0].node != "ok" {
		t.Fatalf("entries = %+v, want only ok", src.entries)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], `"x"`) {
		t.Fatalf("logged = %q, want one line about node x", logged)
	}
}
