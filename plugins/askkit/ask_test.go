package askkit

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func TestResolveAskPolicyInheritance(t *testing.T) {
	def := core.Definition{
		Factory: runtimekit.Set(core.FactoryConfig{Name: "f", Effects: map[string]core.EffectPluginConfig{
			"ask": {Config: map[string]any{
				"channels":         []any{"slack", "tracker"},
				"wait_timeout":     "20m",
				"poll_interval":    "4m",
				"fallback_outcome": "ask",
			}},
		}, Environments: map[string]core.EnvironmentSpec{
			"main": {},
		}}, runtimekit.Declared{Roles: map[string]runtimekit.RoleSpec{
			"developer": {Settings: map[string]any{
				"ask": map[string]any{
					"enabled":      true,
					"wait_timeout": "30m",
				},
			}},
			"reviewer": {},
		}, Agents: map[string]runtimekit.AgentSpec{
			"dev": {Role: "developer"},
			"rev": {Role: "reviewer"},
		}}),
		Workflow: core.WorkflowConfig{
			Nodes: map[string]core.NodeSpec{
				"implement": {Agent: "dev"},
				"review":    {Agent: "rev"},
			},
		},
	}

	devPol, err := ResolveAskPolicy(def, "main", "implement")
	if err != nil {
		t.Fatal(err)
	}
	if !devPol.Enabled || devPol.WaitTimeout != 30*time.Minute || devPol.PollInterval != 4*time.Minute {
		t.Fatalf("dev policy = %+v, want enabled=true wait=30m poll=4m", devPol)
	}
	if got := AskCommandExample(devPol, ""); got != `factory ask slack,tracker "<question>" --wait 30m` {
		t.Fatalf("example = %q", got)
	}

	revPol, err := ResolveAskPolicy(def, "main", "review")
	if err != nil {
		t.Fatal(err)
	}
	if revPol.Enabled {
		t.Fatalf("reviewer should not have ask enabled: %+v", revPol)
	}
}

func TestAskMarkerAndHumanRepliesAfter(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	m1 := AskMarker{ID: "q-1", At: t0.Format(time.RFC3339), Channels: []string{"slack", "tracker"}}
	m2 := AskMarker{ID: "q-2", At: t0.Add(10 * time.Minute).Format(time.RFC3339), Channels: []string{"tracker"}}

	comments := []trackerkit.Comment{
		{ID: "1", Body: FormatAskComment(m1, "First question?"), IsBot: true, CreatedAt: t0},
		{ID: "2", Body: "Answer to first", IsBot: false, CreatedAt: t0.Add(2 * time.Minute)},
		{ID: "3", Body: FormatAskComment(m2, "Second question?"), IsBot: true, CreatedAt: t0.Add(10 * time.Minute)},
	}

	latest, ok := LatestAskMarker(comments)
	if !ok || latest.ID != "q-2" {
		t.Fatalf("latest=%+v ok=%v, want q-2", latest, ok)
	}
	if replies := HumanRepliesAfter(comments, "q-2", t0.Add(10*time.Minute)); len(replies) != 0 {
		t.Fatalf("expected 0 replies to q-2, got %+v", replies)
	}

	comments = append(comments, trackerkit.Comment{ID: "4", Body: "Answer to second", IsBot: false, CreatedAt: t0.Add(12 * time.Minute)})
	replies := HumanRepliesAfter(comments, "q-2", t0.Add(10*time.Minute))
	if len(replies) != 1 || replies[0].Body != "Answer to second" {
		t.Fatalf("replies = %+v, want [Answer to second]", replies)
	}
}

func TestAskSocketRoundTrip(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var received core.Event
	sock, cleanup, err := StartAskServer(ctx, t.TempDir(), func(_ context.Context, ev core.Event) (int, error) {
		received = ev
		if ev.Key == "fail" {
			return 0, errors.New("boom")
		}
		return 1, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()

	applied, err := SendViaAskSocket(ctx, sock, core.Event{Key: "ev-1", Kind: "ask.requested", Data: map[string]any{"question": "ok?"}})
	if err != nil || applied != 1 || received.Key != "ev-1" {
		t.Fatalf("applied=%d err=%v received=%+v", applied, err, received)
	}
	if _, err := SendViaAskSocket(ctx, sock, core.Event{Key: "fail"}); err == nil {
		t.Fatal("expected error from ask socket")
	}
}

func TestStartAskServerCleanupDoesNotLeakGoroutine(t *testing.T) {
	before := runtime.NumGoroutine()
	_, cleanup, err := StartAskServer(context.Background(), t.TempDir(), func(_ context.Context, _ core.Event) (int, error) {
		return 1, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	// Allow Go scheduler a moment to reap exited goroutines.
	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before {
		t.Fatalf("goroutine count leaked: before=%d after=%d", before, got)
	}
}
