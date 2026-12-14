package local_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/ask"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/webhook"
)

// TestRunTaskServesAskSocketWhileHoldingTaskLock verifies that an ask-enabled role running
// under the local driver receives FACTORY_ASK_SOCKET + FACTORY_ENV/TASK/DIR and can apply
// the separate `ask` effect immediately while the driver holds the task lock.
func TestRunTaskServesAskSocketWhileHoldingTaskLock(t *testing.T) {
	markerFile := filepath.Join(t.TempDir(), "env.json")
	releaseFile := filepath.Join(t.TempDir(), "release")
	script := `set -e
printf '{"dir":"%s","env":"%s","task":"%s","sock":"%s"}\n' "$FACTORY_DIR" "$FACTORY_ENV" "$FACTORY_TASK" "$FACTORY_ASK_SOCKET" > "` + markerFile + `"
while [ ! -f "` + releaseFile + `" ]; do sleep 0.02; done
factory outcome done --note 'continued after ask'
`
	f := newFixture(t, script)
	var mu sync.Mutex
	var notifyBodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		notifyBodies = append(notifyBodies, string(b))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	if err := f.reg.Register(notifications.Plugin()); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.Register(webhook.Plugin()); err != nil {
		t.Fatal(err)
	}
	if err := f.reg.Register(ask.Plugin()); err != nil {
		t.Fatal(err)
	}

	rk := runtimekit.Config(f.def)
	f.def.Factory.Config[notifications.Section] = notifications.Config{
		DefaultChannel: "chat",
		Channels: map[string]map[string]any{
			"chat": {"type": "webhook", "url": srv.URL},
		},
	}
	f.def.Factory.Effects = map[string]core.EffectPluginConfig{
		"ask": {Config: map[string]any{"channels": []any{"chat", "tracker"}, "wait_timeout": "30m", "poll_interval": "5m"}},
	}
	role := rk.Roles["dev"]
	role.Settings = map[string]any{
		"ask": map[string]any{
			"enabled":          true,
			"fallback_outcome": "ask",
		},
	}
	rk.Roles["dev"] = role
	f.def.Factory = runtimekit.Set(f.def.Factory, rk)

	devNode := f.def.Workflow.Nodes["dev"]
	devNode.Config = map[string]any{"output": "read-only"}
	devNode.Outcomes = map[string]core.OutcomeSpec{
		"done": {Do: effects{{"stage.set": "done"}}},
		"ask":  {Do: effects{{"stage.set": "done"}}},
	}
	f.def.Workflow.Nodes["dev"] = devNode

	doneCh := make(chan error, 1)
	go func() {
		_, err := f.surf.RunTask(context.Background(), f.sync(), core.TaskRef{Tracker: "tasks", ID: "T-1"}, core.RunOpts{Step: true})
		doneCh <- err
	}()

	var gotEnv struct {
		Dir  string `json:"dir"`
		Env  string `json:"env"`
		Task string `json:"task"`
		Sock string `json:"sock"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(markerFile)
		if err == nil && len(raw) > 0 {
			if err := json.Unmarshal(raw, &gotEnv); err == nil && gotEnv.Sock != "" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if gotEnv.Sock == "" || gotEnv.Env != "main" || gotEnv.Task != "T-1" || gotEnv.Dir != f.def.Dir {
		_ = os.WriteFile(releaseFile, []byte("go"), 0o644)
		t.Fatalf("captured agent env = %+v, want sock + env=main + task=T-1 + dir=%s", gotEnv, f.def.Dir)
	}

	// While the agent is still running (and the local driver holds the task lock), send an ask event via FACTORY_ASK_SOCKET.
	applied, err := askkit.SendViaAskSocket(context.Background(), gotEnv.Sock, core.Event{
		Key:         "ask-live-1",
		Kind:        ask.EventAskRequested,
		Environment: gotEnv.Env,
		Task:        core.TaskRef{Tracker: "tasks", ID: gotEnv.Task},
		Data: map[string]any{
			"question_id": "q-live",
			"asked_at":    time.Now().UTC().Format(time.RFC3339),
			"question":    "Approve live question?",
			"channels":    []string{"chat", "tracker"},
			"node":        "dev",
		},
	})
	_ = os.WriteFile(releaseFile, []byte("go"), 0o644)
	if err != nil || applied != 1 {
		t.Fatalf("SendViaAskSocket applied=%d err=%v", applied, err)
	}
	if err := <-doneCh; err != nil {
		t.Fatalf("RunTask failed: %v", err)
	}

	mu.Lock()
	gotBodies := append([]string(nil), notifyBodies...)
	mu.Unlock()
	if len(gotBodies) != 1 || !strings.Contains(gotBodies[0], "Approve live question?") {
		t.Fatalf("chat webhook notifications = %q, want 1 live question", gotBodies)
	}
	rawTask, err := os.ReadFile(filepath.Join(f.tasksDir, "T-1.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawTask), "Approve live question?") || !strings.Contains(string(rawTask), "<!-- factory:ask ") {
		t.Fatalf("tracker task file missing live ask comment:\n%s", rawTask)
	}
	if !strings.Contains(string(rawTask), "stage: done") {
		t.Fatalf("expected task to finish in stage done:\n%s", rawTask)
	}
}
