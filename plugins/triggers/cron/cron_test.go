package cron

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

func utc(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// compile builds the trigger plan of def with the plugins that declare schedule and human nodes.
func compile(t *testing.T, def core.Definition) *core.CompiledWorkflow {
	t.Helper()
	r := core.NewRegistry()
	for _, p := range []core.Plugin{triggerkit.Plugin(), runtimekit.Plugin()} {
		if err := r.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	def.Factory = runtimekit.Set(def.Factory, runtimekit.Declared{Agents: map[string]runtimekit.AgentSpec{
		"person": {Harness: "human"}, "bot": {Harness: "command"}}})
	cw, err := core.Compile(def, r)
	if err != nil {
		t.Fatal(err)
	}
	return cw
}

func TestRunEmitsTicksOnFakeClock(t *testing.T) {
	def := core.Definition{
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{
			"nightly": {Agent: "bot", Environment: "prod", Config: map[string]any{"schedule": "0 * * * *"}},
			"halfway": {Agent: "bot", Environment: "prod", Config: map[string]any{"schedule": "30 * * * *"}},
			"manual":  {Agent: "person", Environment: "prod", Config: map[string]any{"schedule": "* * * * *"}},
			"idle":    {Agent: "bot", Environment: "prod"},
		}},
	}
	src, err := NewSource(compile(t, def))
	if err != nil {
		t.Fatal(err)
	}
	now := utc("2026-01-01T00:10:00Z")
	src.Now = func() time.Time { return now }
	src.Wait = func(_ context.Context, until time.Time) error { now = until; return nil }

	ctx, cancel := context.WithCancel(context.Background())
	var got []core.Event
	err = src.Run(ctx, func(ev core.Event) error {
		got = append(got, ev)
		if len(got) == 3 {
			cancel()
		}
		return nil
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
			ev.Key != core.EffectKey("cron", "prod", w.node, w.at) || ev.Data["schedule"] != def.Workflow.Nodes[w.node].Config["schedule"] {
			t.Errorf("event %d = %+v, want node %s at %s", i, ev, w.node, w.at)
		}
	}
}

func TestRunWithoutSchedulesBlocksUntilCancel(t *testing.T) {
	src, err := NewSource(compile(t, core.Definition{}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := src.Run(ctx, func(core.Event) error { t.Error("unexpected event"); return nil }); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("Run returned before ctx ended")
	}
}

func TestPluginRegistersSourceFromTheTriggerPlan(t *testing.T) {
	r := core.NewRegistry()
	for _, p := range []core.Plugin{Plugin(), triggerkit.Plugin()} {
		if err := r.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	fn, ok := core.LookupEventSource(r, "cron")
	if !ok {
		t.Fatal("cron source not registered")
	}
	def := core.Definition{Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{
		"ok":   {Config: map[string]any{"schedule": "30 9 * * *", "timezone": "Europe/Berlin"}},
		"idle": {},
	}}}
	es, err := fn(def, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	src := es.(*Source)
	if len(src.entries) != 1 || src.entries[0].node != "ok" {
		t.Fatalf("entries = %+v, want only ok", src.entries)
	}
	if got, want := src.entries[0].sched.Next(utc("2026-01-01T00:00:00Z")), utc("2026-01-01T08:30:00Z"); !got.Equal(want) {
		t.Fatalf("next = %v, want %v: the timezone of the plan applies", got, want)
	}
	def.Workflow.Nodes["x"] = core.NodeSpec{Config: map[string]any{"schedule": "nope"}}
	if _, err := fn(def, map[string]any{}); err == nil || !strings.Contains(err.Error(), `"x"`) {
		t.Fatalf("a bad schedule must fail the workflow compile, got %v", err)
	}
}

func TestRunRetriesTickWhoseEmitFails(t *testing.T) {
	def := core.Definition{Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{
		"nightly": {Agent: "bot", Environment: "prod", Config: map[string]any{"schedule": "0 * * * *"}},
	}}}
	src, err := NewSource(compile(t, def))
	if err != nil {
		t.Fatal(err)
	}
	now := utc("2026-01-01T00:10:00Z")
	src.Now = func() time.Time { return now }
	src.Wait = func(_ context.Context, until time.Time) error { now = until; return nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failures := 2
	var attempts, stored []string
	err = src.Run(ctx, func(ev core.Event) error {
		attempts = append(attempts, ev.At.Format(time.RFC3339))
		if failures > 0 {
			failures--
			return errors.New("journal busy")
		}
		stored = append(stored, ev.At.Format(time.RFC3339))
		if len(stored) == 2 {
			cancel()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	wantAttempts := "2026-01-01T01:00:00Z,2026-01-01T01:00:00Z,2026-01-01T01:00:00Z,2026-01-01T02:00:00Z"
	if got := strings.Join(attempts, ","); got != wantAttempts {
		t.Fatalf("attempts = %s, want %s", got, wantAttempts)
	}
	if wantStored := "2026-01-01T01:00:00Z,2026-01-01T02:00:00Z"; strings.Join(stored, ",") != wantStored {
		t.Fatalf("stored = %v, want %s", stored, wantStored)
	}
}
