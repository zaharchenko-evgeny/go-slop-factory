package execplugin_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/execplugin"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// TestHelperProcess runs an in-binary stdio JSON-RPC plugin subprocess when GO_WANT_EXECPLUGIN_HELPER=1.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_EXECPLUGIN_HELPER") != "1" {
		return
	}
	recordFile := os.Getenv("EXECPLUGIN_RECORD_FILE")
	h := execplugin.ServerHandlers{
		Tracker: &memTracker{stage: "triage"},
		VCS:     &memVCS{},
		Effect:  &fileEffect{path: recordFile},
		Channel: &fileChannel{path: recordFile},
	}
	if err := execplugin.Serve(context.Background(), os.Stdin, os.Stdout, h); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

type memTracker struct {
	stage string
}

func (m *memTracker) Name() string { return "mem" }
func (m *memTracker) ReadTask(_ context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	return core.TaskFacts{ID: ref.ID, Tracker: ref.Tracker, Stage: m.stage, Title: "External task"}, nil
}
func (m *memTracker) ListActive(_ context.Context, _ map[string]string) ([]core.TaskRef, error) {
	return []core.TaskRef{{ID: "EXT-1"}}, nil
}
func (m *memTracker) EnsureStages(_ context.Context, _ []string) error { return nil }
func (m *memTracker) Apply(_ context.Context, eff core.Effect) error {
	if eff.Kind == core.EffectStageSet {
		if s, ok := eff.Args["value"].(string); ok {
			m.stage = s
		}
	}
	return nil
}
func (m *memTracker) Poll(_ context.Context, _ map[string]string, _ time.Time) ([]core.Event, error) {
	return nil, nil
}

type memVCS struct{}

func (m *memVCS) Name() string { return "mem-vcs" }
func (m *memVCS) ReadPR(_ context.Context, repo core.RepoSpec, branch string) (*vcs.PRFacts, error) {
	return &vcs.PRFacts{Number: 7, Repo: repo.Name, Branch: branch, Head: "abc123", CI: "green"}, nil
}
func (m *memVCS) PushBranch(_ context.Context, _, _ string) (string, error) { return "abc123", nil }
func (m *memVCS) Apply(_ context.Context, _ core.Effect) error              { return nil }

type fileEffect struct{ path string }

func (f *fileEffect) Name() string    { return "file-effect" }
func (f *fileEffect) Kinds() []string { return []string{"custom.ping"} }
func (f *fileEffect) Apply(_ context.Context, eff core.Effect) error {
	if eff.Kind == "custom.hang" {
		time.Sleep(time.Hour) // a hung plugin: only a kill ends it
	}
	return os.WriteFile(f.path, []byte("effect:"+eff.Kind+":"+eff.Key), 0o644)
}

type fileChannel struct{ path string }

func (f *fileChannel) Name() string { return "file-channel" }
func (f *fileChannel) Send(_ context.Context, msg notifications.Message) error {
	return os.WriteFile(f.path, []byte("channel:"+msg.Recipient+":"+msg.Title), 0o644)
}

func helperConfig(t *testing.T, recordFile string) map[string]any {
	t.Helper()
	return map[string]any{
		"command": os.Args[0],
		"args":    []string{"-test.run=TestHelperProcess"},
		"env": []string{
			"GO_WANT_EXECPLUGIN_HELPER=1",
			"EXECPLUGIN_RECORD_FILE=" + recordFile,
		},
		"timeout": "10s",
	}
}

func TestExecPluginAllFourSeamsAndEngineIntegration(t *testing.T) {
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{trackerkit.Plugin(), vcs.Plugin(), runtimekit.Plugin(), notifications.Plugin()} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Register(execplugin.Plugin()); err != nil {
		t.Fatal(err)
	}

	effRecord := filepath.Join(t.TempDir(), "eff.txt")
	chRecord := filepath.Join(t.TempDir(), "ch.txt")

	effCfg := helperConfig(t, effRecord)
	effCfg["kinds"] = []string{"custom.ping"}

	def := core.Definition{
		Factory: core.FactoryConfig{
			Name: "exec-test",
			Trackers: map[string]core.ProviderConfig{
				"ext": {Adapter: "exec", Config: map[string]any{"extra": helperConfig(t, effRecord)}},
			},
			VCS: map[string]core.ProviderConfig{
				"extvcs": {Adapter: "exec", Config: map[string]any{"extra": helperConfig(t, effRecord)}},
			},
			Effects: map[string]core.EffectPluginConfig{
				"ping": {Adapter: "exec", Config: effCfg},
			},
			Config: map[string]any{notifications.Section: notifications.Config{
				DefaultChannel: "email",
				Channels: map[string]map[string]any{
					"email": func() map[string]any {
						m := helperConfig(t, chRecord)
						m["type"] = "exec"
						return m
					}(),
				},
			}},
			Environments: map[string]core.EnvironmentSpec{
				"main": {
					Tracker: "ext",
					VCS:     "extvcs",
					Repos:   []core.RepoSpec{{Name: "app", URL: "https://example.com/app.git", Write: true}},
				},
			},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{
				Final:   []string{"done"},
				Working: map[string]core.WorkingStageSpec{"triage": {Node: "triage", Timeout: "30m"}},
			},
			Rules: []core.RawRule{{
				ID:   "on-triage",
				On:   []string{core.EventStageChanged},
				When: `task.stage == "triage" && pr.ci == "green"`,
				Do: []map[string]any{
					{"custom.ping": map[string]any{"value": "hello"}},
					{"notify": map[string]any{"recipient": "dev@example.com", "title": "Triaged"}},
					{"stage.set": "done"},
				},
			}},
		},
	}

	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if errs := core.ValidateAgainstRegistry(cw, reg, ""); len(errs) > 0 {
		t.Fatalf("ValidateAgainstRegistry: %v", errs)
	}
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer func() {
		if err := eng.Close(); err != nil {
			t.Errorf("close engine: %v", err)
		}
	}()

	res, err := eng.Tick(context.Background(), core.Event{
		Key:         "ev1",
		Kind:        core.EventStageChanged,
		Environment: "main",
		Task:        core.TaskRef{Tracker: "ext", ID: "EXT-1"},
	}, nil, core.ProcessOpts{})
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if res.Applied != 3 {
		t.Fatalf("want 3 applied effects, got %d", res.Applied)
	}

	// Verify tracker state mutated inside persistent child process.
	trExt, ok := eng.Tracker("ext")
	if !ok {
		t.Fatal("missing tracker ext")
	}
	tf, err := trExt.ReadTask(context.Background(), core.TaskRef{Tracker: "ext", ID: "EXT-1"})
	if err != nil || tf.Stage != "done" {
		t.Fatalf("expected stage done from external tracker, got %+v (err=%v)", tf, err)
	}

	// Verify custom external effect ran.
	effBytes, err := os.ReadFile(effRecord)
	if err != nil || !strings.HasPrefix(string(effBytes), "effect:custom.ping:") {
		t.Fatalf("expected custom.ping record, got %q (err=%v)", string(effBytes), err)
	}

	// Verify external notification channel ran through plugins/notifications.
	chBytes, err := os.ReadFile(chRecord)
	if err != nil || string(chBytes) != "channel:dev@example.com:Triaged" {
		t.Fatalf("expected channel record, got %q (err=%v)", string(chBytes), err)
	}
}

func TestExecPluginPlainShellScriptAnyLanguage(t *testing.T) {
	// Proves any non-Go script speaking newline-delimited JSON-RPC works out of the box.
	script := filepath.Join(t.TempDir(), "notify.sh")
	outFile := filepath.Join(t.TempDir(), "sent.txt")
	body := `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "` + outFile + `"
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  printf '{"jsonrpc":"2.0","id":%s,"result":{"ok":true}}\n' "$id"
done
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	ch, err := execplugin.NewChannel("sh-notify", map[string]any{"command": script})
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()

	if err := ch.Send(context.Background(), notifications.Message{
		Recipient: "alice@example.com",
		Title:     "Build ready",
		Text:      "PR #10 passed",
	}); err != nil {
		t.Fatalf("Send via shell plugin: %v", err)
	}
	got, err := os.ReadFile(outFile)
	if err != nil || !strings.Contains(string(got), "alice@example.com") {
		t.Fatalf("expected shell plugin to receive message, got %q (err=%v)", string(got), err)
	}
}
