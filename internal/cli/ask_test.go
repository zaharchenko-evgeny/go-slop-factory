package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

type spyChannel struct {
	mu   sync.Mutex
	sent []notifications.Message
}

func (s *spyChannel) Name() string { return "chat" }
func (s *spyChannel) Send(_ context.Context, msg notifications.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, msg)
	return nil
}

func (s *spyChannel) messages() []notifications.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]notifications.Message(nil), s.sent...)
}

type chatChannelPlugin struct{ ch *spyChannel }

func (p chatChannelPlugin) Name() string { return "test-chat-channel" }
func (p chatChannelPlugin) Register(r *core.Registry) error {
	notifications.RegisterChannel(r, "chat", func(string, map[string]any) (notifications.Channel, error) {
		return p.ch, nil
	})
	return nil
}

func writeAskFactory(t *testing.T) (dir string, ch *spyChannel, app *cli.App) {
	t.Helper()
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("FACTORY_SURFACE", "")
	t.Setenv("FACTORY_STAGE", "")
	t.Setenv("FACTORY_OUT", "")
	t.Setenv("FACTORY_ASK_SOCKET", "")
	t.Setenv("FACTORY_ENV", "")
	t.Setenv("FACTORY_TASK", "")
	t.Setenv("FACTORY_TRACKER", "")
	t.Setenv("FACTORY_NODE", "")
	t.Setenv("FACTORY_DIR", "")

	dir = t.TempDir()
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	taskMD := `---
id: T-1
title: Decide API version
stage: in-dev
assignee: alice
---

Need a decision.
`
	if err := os.WriteFile(filepath.Join(tasksDir, "T-1.md"), []byte(taskMD), 0o644); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `name: ask-demo
owner: bob
surface: local
trackers:
  local:
    adapter: markdown
    path: tasks
notifications:
  default_channel: chat
  channels:
    chat: {}
effects:
  ask:
    channels: [chat, tracker]
    wait_timeout: 30m
    poll_interval: 5m
    fallback_outcome: ask
roles:
  developer:
    settings:
      ask:
        enabled: true
        wait_timeout: 30m
        poll_interval: 5m
        fallback_outcome: ask
  reviewer: {}
agents:
  dev: { role: developer, harness: shell }
  rev: { role: reviewer, harness: shell }
environments:
  main:
    tracker: local
surfaces:
  local:
    type: local
`
	workflowYAML := `stages:
  final: [done]
  waiting:
    needs-answers: { wait: 'task.last_human_comment_after_bot' }
  working:
    in-dev: { node: implement, timeout: 60m }
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done: { do: [{ stage.set: done }] }
      ask: { do: [{ stage.set: needs-answers }] }
  review:
    agent: rev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done: { do: [{ stage.set: done }] }
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	ch = &spyChannel{}
	var out, errb bytes.Buffer
	var err error
	app, err = cli.NewApp(strings.NewReader(""), &out, &errb, chatChannelPlugin{ch: ch})
	if err != nil {
		t.Fatal(err)
	}
	return dir, ch, app
}

func runAskCLI(app *cli.App, args ...string) (string, string, error) {
	var out, errb bytes.Buffer
	app.Stdout = &out
	app.Stderr = &errb
	err := app.Run(context.Background(), args)
	return out.String(), errb.String(), err
}

func TestAskReadsFactoryEnvAndFlagsWin(t *testing.T) {
	dir, ch, app := writeAskFactory(t)

	// 1. factory begin includes `ask` metadata for an ask-enabled role.
	beginOut, _, err := runAskCLI(app, "-C", dir, "begin", "--env", "main", "--task", "T-1", "--node", "implement")
	if err != nil {
		t.Fatalf("begin failed: %v\n%s", err, beginOut)
	}
	var beginJSON map[string]any
	if err := json.Unmarshal([]byte(beginOut), &beginJSON); err != nil {
		t.Fatalf("parse begin json: %v", err)
	}
	askMeta, ok := beginJSON["ask"].(map[string]any)
	if !ok || askMeta["enabled"] != true {
		t.Fatalf("begin ask metadata = %+v, want enabled=true", beginJSON["ask"])
	}

	// 2. begin leaves no run identity behind: without flags or FACTORY_TASK, ask has no task.
	_, _, err = runAskCLI(app, "-C", dir, "ask", "Keep v1 API?")
	var exitErr *cli.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 2 || !strings.Contains(err.Error(), "task ID is required") {
		t.Fatalf("ask without identity err = %v, want task ID is required", err)
	}

	// 3. ask reads FACTORY_ENV and FACTORY_NODE; the explicit --task wins over FACTORY_TASK.
	t.Setenv("FACTORY_ENV", "main")
	t.Setenv("FACTORY_NODE", "implement")
	t.Setenv("FACTORY_TASK", "T-from-env")
	askOut, _, err := runAskCLI(app, "-C", dir, "ask", "Keep v1 API?", "--task", "T-1")
	if err != nil {
		t.Fatalf("ask failed: %v\n%s", err, askOut)
	}
	var resp map[string]any
	if err := json.Unmarshal([]byte(askOut), &resp); err != nil {
		t.Fatalf("parse ask json: %v", err)
	}
	if resp["status"] != "sent" {
		t.Fatalf("status = %v, want sent", resp["status"])
	}
	if msgs := ch.messages(); len(msgs) != 1 || msgs[0].Recipient != "alice" || !strings.Contains(msgs[0].Text, "Keep v1 API?") {
		t.Fatalf("chat messages = %+v", msgs)
	}
	rawMD, err := os.ReadFile(filepath.Join(dir, "tasks", "T-1.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawMD), "<!-- factory:ask ") || !strings.Contains(string(rawMD), "Keep v1 API?") {
		t.Fatalf("tracker task file missing question comment:\n%s", rawMD)
	}
}

func TestAskWaitAnsweredAndTimeout(t *testing.T) {
	dir, _, app := writeAskFactory(t)
	t.Setenv("FACTORY_DIR", dir)
	t.Setenv("FACTORY_ENV", "main")
	t.Setenv("FACTORY_TASK", "T-1")
	t.Setenv("FACTORY_NODE", "implement")

	// Timeout path: no human replies within 80ms -> ExitAskTimeout (124).
	timeoutOut, _, err := runAskCLI(app, "ask", "chat,tracker", "Anyone there?", "--wait", "80ms", "--interval", "25ms")
	var exitErr *cli.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != cli.ExitAskTimeout {
		t.Fatalf("err = %v, want ExitAskTimeout (%d); out=%s", err, cli.ExitAskTimeout, timeoutOut)
	}
	var toResp map[string]any
	if err := json.Unmarshal([]byte(timeoutOut), &toResp); err != nil {
		t.Fatalf("parse timeout json: %v", err)
	}
	if toResp["status"] != "timeout" || toResp["fallback_outcome"] != "ask" {
		t.Fatalf("timeout response = %+v", toResp)
	}

	// Answered path: append a human reply to the markdown task frontmatter while `factory ask --wait` is polling.
	taskPath := filepath.Join(dir, "tasks", "T-1.md")
	go func() {
		// Wait until the bot comment is written, then append a human comment to the YAML frontmatter.
		for range 40 {
			time.Sleep(15 * time.Millisecond)
			raw, err := os.ReadFile(taskPath)
			if err != nil || !strings.Contains(string(raw), "Keep v1?") {
				continue
			}
			reply := "    - id: h-1\n      author: alice\n      body: Yes, keep v1.\n      is_bot: false\n"
			updated := strings.Replace(string(raw), "\n---\n", "\n"+reply+"---\n", 1)
			_ = os.WriteFile(taskPath, []byte(updated), 0o644)
			return
		}
	}()

	ansOut, _, err := runAskCLI(app, "ask", "chat,tracker", "Keep v1?", "--wait", "1s", "--interval", "25ms")
	if err != nil {
		t.Fatalf("ask wait failed: %v\n%s", err, ansOut)
	}
	var ansResp struct {
		Status   string               `json:"status"`
		Comments []trackerkit.Comment `json:"comments"`
	}
	if err := json.Unmarshal([]byte(ansOut), &ansResp); err != nil {
		t.Fatalf("parse answered json: %v", err)
	}
	if ansResp.Status != "answered" || len(ansResp.Comments) != 1 || !strings.Contains(ansResp.Comments[0].Body, "Yes, keep v1.") {
		t.Fatalf("answered response = %+v", ansResp)
	}
}

func TestAskValidationRejectsDisabledRoleAndWaitWithoutTracker(t *testing.T) {
	dir, _, app := writeAskFactory(t)

	// Reviewer role does not enable ask.
	_, _, err := runAskCLI(app, "-C", dir, "ask", "--env", "main", "--task", "T-1", "--node", "review", "chat,tracker", "Question?")
	if err == nil || !strings.Contains(err.Error(), "not configured to ask") {
		t.Fatalf("expected disabled role error, got %v", err)
	}

	// --wait without tracker channel is rejected.
	_, _, err = runAskCLI(app, "-C", dir, "ask", "--env", "main", "--task", "T-1", "--node", "implement", "chat", "Question?", "--wait", "5m")
	if err == nil || !strings.Contains(err.Error(), `requires "tracker"`) {
		t.Fatalf("expected tracker channel error, got %v", err)
	}
}
