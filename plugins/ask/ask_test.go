package ask_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/ask"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

type memTracker struct {
	mu       sync.Mutex
	name     string
	title    string
	stage    string
	assignee string
	url      string
	comments []trackerkit.Comment
}

func (m *memTracker) Name() string { return m.name }
func (m *memTracker) ReadTask(_ context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tf := core.TaskFacts{ID: ref.ID, Tracker: m.name, Title: m.title, Stage: m.stage, URL: m.url}
	trackerkit.SetTaskData(&tf, trackerkit.TaskInfo{
		Assignee:                 m.assignee,
		Comments:                 append([]trackerkit.Comment(nil), m.comments...),
		LastHumanCommentAfterBot: trackerkit.LastHumanAfterBot(m.comments),
	})
	return tf, nil
}
func (m *memTracker) ListActive(context.Context, map[string]string) ([]core.TaskRef, error) {
	return nil, nil
}
func (m *memTracker) EnsureStages(context.Context, []string) error { return nil }
func (m *memTracker) Poll(context.Context, map[string]string, time.Time) ([]core.Event, error) {
	return nil, nil
}
func (m *memTracker) Apply(_ context.Context, eff core.Effect) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if eff.Kind == trackerkit.EffectCommentPut {
		m.comments = append(m.comments, trackerkit.Comment{
			ID:        eff.Key,
			Author:    "factory",
			Body:      trackerkit.Str(eff.Args["body"]),
			IsBot:     true,
			CreatedAt: time.Now().UTC(),
		})
	}
	return nil
}

type fakeChannel struct {
	mu      sync.Mutex
	name    string
	failN   int
	sent    []notifications.Message
	failErr error
}

func (f *fakeChannel) Name() string { return f.name }
func (f *fakeChannel) Send(_ context.Context, msg notifications.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failN > 0 {
		f.failN--
		return f.failErr
	}
	f.sent = append(f.sent, msg)
	return nil
}

func testRegistry(tr core.Tracker, ch notifications.Channel) *core.Registry {
	reg := core.NewRegistry()
	_ = reg.Register(trackerkit.Plugin())
	_ = reg.Register(runtimekit.Plugin())
	_ = reg.Register(notifications.Plugin())
	_ = reg.Register(ask.Plugin())
	reg.RegisterTracker("mem", func(string, core.ProviderConfig) (core.Tracker, error) { return tr, nil })
	notifications.RegisterChannel(reg, ch.Name(), func(string, map[string]any) (notifications.Channel, error) { return ch, nil })
	return reg
}

func TestAskEffectPostsTrackerAndNotificationAndExposesFacts(t *testing.T) {
	tr := &memTracker{name: "issues", title: "Fix login", stage: "in-dev", assignee: "alice", url: "https://example.test/issues/42"}
	ch := &fakeChannel{name: "chat"}
	reg := testRegistry(tr, ch)

	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:     "demo",
			Trackers: map[string]core.ProviderConfig{"issues": {Adapter: "mem"}},
			Config:   map[string]any{notifications.Section: notifications.Config{DefaultChannel: "chat", Channels: map[string]map[string]any{"chat": {}}}},
			Effects: map[string]core.EffectPluginConfig{
				"ask": {Config: map[string]any{"channels": []any{"chat", "tracker"}, "wait_timeout": "30m", "poll_interval": "5m"}},
			},
			Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "issues"}},
		},
		Workflow: core.WorkflowConfig{Stages: core.StagesConfig{Final: []string{"done"}}},
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	// Explicit effects.ask must not result in a duplicate ask handler.
	if got := len(eng.Handlers(ask.EffectAsk)); got != 1 {
		t.Fatalf("ask handler count = %d, want 1", got)
	}

	ev := core.Event{
		Key:         "ask-ev-1",
		Kind:        ask.EventAskRequested,
		Environment: "main",
		Task:        core.TaskRef{Tracker: "issues", ID: "42"},
		Data: map[string]any{
			"question_id": "q-1",
			"asked_at":    "2026-12-08T12:00:00Z",
			"question":    "Keep v1? Token ghp_123456789012345678901234567890123456",
			"channels":    []string{"chat", "tracker"},
			"node":        "implement",
		},
	}
	pr, err := eng.ProcessEvent(context.Background(), ev, nil, core.ProcessOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if pr.Tick == nil || pr.Tick.Applied != 1 {
		t.Fatalf("tick=%+v, want 1 applied effect", pr.Tick)
	}
	if len(tr.comments) != 1 {
		t.Fatalf("tracker comments = %d, want 1", len(tr.comments))
	}
	m, ok := askkit.ParseAskMarker(tr.comments[0].Body)
	if !ok || m.ID != "q-1" || m.Node != "implement" {
		t.Fatalf("marker=%+v ok=%v", m, ok)
	}
	if strings.Contains(tr.comments[0].Body, "123456") || !strings.Contains(tr.comments[0].Body, "[REDACTED]") {
		t.Fatalf("tracker comment leaked secret: %s", tr.comments[0].Body)
	}
	if len(ch.sent) != 1 || ch.sent[0].Recipient != "alice" || !strings.Contains(ch.sent[0].Text, "Fix login") {
		t.Fatalf("notifications = %+v", ch.sent)
	}

	facts, err := eng.ReadFacts(context.Background(), "main", core.TaskRef{Tracker: "issues", ID: "42"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	askFacts, ok := facts.Namespaces["ask"].(map[string]any)
	if !ok || askFacts["notified"] != true || askFacts["question_id"] != "q-1" {
		t.Fatalf("ask facts = %+v", facts.Namespaces["ask"])
	}
}

func TestAskEffectDedupPerChannelOnRetry(t *testing.T) {
	tr := &memTracker{name: "issues", title: "Task", stage: "in-dev"}
	ch := &fakeChannel{name: "chat", failN: 1, failErr: errors.New("transient")}
	reg := testRegistry(tr, ch)

	def := core.Definition{
		Factory: core.FactoryConfig{
			Name:         "demo",
			Trackers:     map[string]core.ProviderConfig{"issues": {Adapter: "mem"}},
			Config:       map[string]any{notifications.Section: notifications.Config{DefaultChannel: "chat", Channels: map[string]map[string]any{"chat": {}}}},
			Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "issues"}},
		},
		Workflow: core.WorkflowConfig{Stages: core.StagesConfig{Final: []string{"done"}}},
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	ev := core.Event{
		Key:         "ask-ev-retry",
		Kind:        ask.EventAskRequested,
		Environment: "main",
		Task:        core.TaskRef{Tracker: "issues", ID: "9"},
		Data: map[string]any{
			"question_id": "q-retry",
			"question":    "Proceed?",
			"channels":    []string{"tracker", "chat"},
		},
	}
	if _, err := eng.ProcessEvent(context.Background(), ev, nil, core.ProcessOpts{}); err == nil {
		t.Fatal("expected first attempt to fail on transient chat error")
	}
	if _, err := eng.ProcessEvent(context.Background(), ev, nil, core.ProcessOpts{}); err != nil {
		t.Fatalf("second attempt failed: %v", err)
	}
	if len(tr.comments) != 1 || len(ch.sent) != 1 {
		t.Fatalf("tracker comments=%d chat sent=%d, want 1 and 1", len(tr.comments), len(ch.sent))
	}
}

func TestValidateAskRejectsBadRoleConfig(t *testing.T) {
	tr := &memTracker{name: "issues"}
	ch := &fakeChannel{name: "chat"}
	reg := testRegistry(tr, ch)

	def := core.Definition{
		Factory: runtimekit.Set(core.FactoryConfig{Name: "demo", Trackers: map[string]core.ProviderConfig{"issues": {Adapter: "mem"}}, Config: map[string]any{notifications.Section: notifications.Config{Channels: map[string]map[string]any{"chat": {}}}}, Environments: map[string]core.EnvironmentSpec{"main": {Tracker: "issues"}}}, runtimekit.Declared{Roles: map[string]runtimekit.RoleSpec{
			"dev": {Settings: map[string]any{
				"ask": map[string]any{
					"enabled":          true,
					"channels":         []any{"unknown-ch"},
					"wait_timeout":     "30m",
					"fallback_outcome": "missing",
				},
			}},
		}, Agents: map[string]runtimekit.AgentSpec{"dev": {Role: "dev"}}}),
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}},
			Nodes: map[string]core.NodeSpec{
				"impl": {
					Agent:    "dev",
					Outcomes: map[string]core.OutcomeSpec{"done": {}},
				},
			},
		},
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	errs := core.ValidateAgainstRegistry(cw, reg, "")
	joined := errors.Join(errs...).Error()
	for _, want := range []string{"unknown-ch", "requires \"tracker\"", "fallback_outcome \"missing\""} {
		if !strings.Contains(joined, want) {
			t.Errorf("validation errors %q missing %q", joined, want)
		}
	}
}
