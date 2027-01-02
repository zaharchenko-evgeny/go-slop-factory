package cli_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
)

const operatorFactory = `name: shop
description: The web shop.
owner: me
surface: local
environments: { app: {} }
roles: { operator: { prompt: operator.md } }
groups:
  approvers: { people: { logins: [me] } }
agents:
  worker: { harness: shell, settings: { command: "true" } }
surfaces:
  local: { type: local, executor: host }
executors:
  host: { type: worktree }
`

const operatorWorkflow = `stages:
  final: [done]
  waiting:
    questions: { wait: task.last_human_comment_after_bot }
  working:
    build: { node: build, timeout: 10m }
    approval: { node: approval, timeout: 10m }
settings:
  environments: [app]
nodes:
  build:
    agent: worker
    on: [stage.changed]
    when: task.stage == "build"
    output: read-only
    outcomes:
      finished: { do: [{ stage.set: approval }] }
  approval:
    agent: approvers
    on: [stage.changed]
    when: task.stage == "approval"
    output: read-only
    outcomes:
      merge: { do: [{ stage.set: done }] }
rules:
  - id: tell
    on: [stage.changed]
    when: task.stage == "done" && task.title == "Breaks"
    do: [{ message.send: { name: told, key: nobody, payload: { task: $task.id } } }]
`

// mcpClient speaks to a server over pipes, the way Claude Code does.
type mcpClient struct {
	t      *testing.T
	in     io.Writer
	out    *bufio.Scanner
	id     int
	answer string   // the action that the person takes in a dialog
	asked  []string // the dialogs they saw
}

func startOperator(t *testing.T, capabilities, answer string, args ...string) *mcpClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	app, err := cli.NewApp(inR, outW, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- app.Run(context.Background(), append([]string{"mcp", "--operator"}, args...))
		outW.Close()
	}()
	t.Cleanup(func() {
		inW.Close()
		go io.Copy(io.Discard, outR)
		if err := <-done; err != nil {
			t.Errorf("server: %v", err)
		}
	})
	c := &mcpClient{t: t, in: inW, out: bufio.NewScanner(outR), answer: answer}
	c.out.Buffer(nil, 16<<20)
	res := c.request("initialize", `{"protocolVersion":"2025-06-18","capabilities":`+capabilities+`}`)
	if !strings.Contains(string(res), `"protocolVersion":"2025-06-18"`) || !strings.Contains(string(res), "never do a task yourself") {
		t.Fatalf("initialize: %s", res)
	}
	return c
}

func (c *mcpClient) write(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, line+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *mcpClient) send(method, params string) int {
	c.t.Helper()
	c.id++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": json.RawMessage(params)})
	c.write(string(b))
	return c.id
}

func (c *mcpClient) request(method, params string) json.RawMessage {
	c.t.Helper()
	return c.wait(c.send(method, params))
}

// wait reads up to the response to id and answers the dialogs on the way.
func (c *mcpClient) wait(id int) json.RawMessage {
	c.t.Helper()
	for c.out.Scan() {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Message string `json:"message"`
			} `json:"params"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(c.out.Bytes(), &m); err != nil {
			c.t.Fatalf("not JSON-RPC: %s", c.out.Text())
		}
		if m.Method == "elicitation/create" {
			c.asked = append(c.asked, m.Params.Message)
			c.write(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"action":"` + c.answer + `"}}`)
			continue
		}
		var got int
		if json.Unmarshal(m.ID, &got) == nil && got == id {
			return m.Result
		}
	}
	c.t.Fatalf("the server ended before it answered: %v", c.out.Err())
	return nil
}

func (c *mcpClient) tool(name, arguments string) (string, bool) {
	c.t.Helper()
	var res struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	raw := c.request("tools/call", `{"name":"`+name+`","arguments":`+arguments+`}`)
	if err := json.Unmarshal(raw, &res); err != nil || len(res.Content) != 1 {
		c.t.Fatalf("%s: %v %s", name, err, raw)
	}
	return res.Content[0].Text, res.IsError
}

// expect calls a tool and checks that its answer holds each of want.
func (c *mcpClient) expect(isError bool, name, arguments string, want ...string) string {
	c.t.Helper()
	text, failed := c.tool(name, arguments)
	for _, w := range want {
		if failed != isError || !strings.Contains(text, w) {
			c.t.Fatalf("%s %s: error %t, want %t with %q:\n%s", name, arguments, failed, isError, w, text)
		}
	}
	return text
}

func writeOperatorFactory(t *testing.T) string {
	t.Helper()
	t.Setenv("FACTORY_STATE", t.TempDir())
	dir := filepath.Join(t.TempDir(), "shop")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"factory.yaml": operatorFactory, "workflow.yaml": operatorWorkflow, "operator.md": "Write like a pirate.\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"registry", "add", dir}, {"-C", dir, "deploy"}} {
		if _, errOut, err := execCLI(t, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, errOut)
		}
	}
	return dir
}

func createdRef(t *testing.T, text string) string {
	t.Helper()
	var res struct {
		Created []struct {
			Ref string `json:"ref"`
		} `json:"created"`
	}
	if err := json.Unmarshal([]byte(text), &res); err != nil || len(res.Created) == 0 {
		t.Fatalf("submit_tasks: %v\n%s", err, text)
	}
	return res.Created[len(res.Created)-1].Ref
}

const elicits = `{"elicitation":{"form":{}}}`

func TestOperatorAsksThePersonBeforeADecision(t *testing.T) {
	writeOperatorFactory(t)
	c := startOperator(t, elicits, "decline")
	c.expect(false, "list_factories", `{}`, `"name":"shop"`, `"description":"The web shop."`, `"environments":[{"name":"app"}]`, `"name":"approval"`, `"can_reply":["local"]`, `"operator_role":"Write like a pirate."`)
	ref := createdRef(t, c.expect(false, "submit_tasks", `{"tasks":[{"title":"Checkout","body":"@/etc/hostname","stage":"questions"}]}`, `"stage":"questions"`))
	arg := func(rest string) string { return `{"ref":"` + ref + `"` + rest + `}` }

	c.expect(false, "show_task", arg(""), `"body":"@/etc/hostname"`, `"who":"person"`)
	c.expect(false, "reply_to_task", arg(`,"text":"-y is fine"`), `"done":"sent"`)
	if len(c.asked) != 0 {
		t.Fatalf("an answer to an open question needs no dialog: %q", c.asked)
	}
	c.expect(false, "show_task", arg(""), `-y is fine`)

	c.expect(true, "move_task", arg(`,"stage":"approval"`), "did not confirm")
	c.expect(false, "show_task", arg(""), `"stage":"questions"`)
	c.answer = "accept"
	c.expect(false, "move_task", arg(`,"stage":"approval"`), `"stage":"approval"`)
	c.answer = "cancel"
	c.expect(true, "reply_to_task", arg(`,"text":"merge"`), "did not confirm")
	c.expect(false, "show_task", arg(""), `"stage":"approval"`)
	c.answer = "accept"
	c.expect(true, "reply_to_task", arg(`,"text":"Go ahead.","decision":"ship"`), `does not take the decision "ship", only: merge`)
	c.expect(false, "reply_to_task", arg(`,"text":"Checked it, go ahead.","decision":"merge"`), `"done":"sent"`)
	if len(c.asked) != 4 || !strings.Contains(c.asked[3], "Decide: merge\n\nPost this comment in your name:\n\nChecked it, go ahead.") || !strings.Contains(c.asked[3], `"Checkout" is in the stage "approval"`) {
		t.Fatalf("dialogs %q", c.asked)
	}
	c.expect(true, "move_task", arg(`,"stage":"nope"`), "unknown stage")
	if len(c.asked) != 4 {
		t.Fatal("a move that cannot work opened a dialog")
	}
}

// The answer is in the tracker, so the agent must not send it again.
func TestOperatorTellsWhatAFailedCommandDid(t *testing.T) {
	writeOperatorFactory(t)
	c := startOperator(t, elicits, "accept")
	ref := createdRef(t, c.expect(false, "submit_tasks", `{"tasks":[{"title":"Breaks","stage":"approval"}]}`, `"ref"`))
	text := c.expect(true, "reply_to_task", `{"ref":"`+ref+`","text":"merge"}`, "do not repeat it", `in the stage "done" now`, "message.send")
	if strings.Contains(text, "can answer at") {
		t.Fatalf("a local database is no link for a person: %s", text)
	}
}

func TestOperatorWithoutDialogsDecidesNothing(t *testing.T) {
	writeOperatorFactory(t)
	c := startOperator(t, `{}`, "")
	ref := createdRef(t, c.expect(false, "submit_tasks", `{"factory":"shop","environment":"app","tasks":[{"title":"A","stage":"approval"}]}`, `"ref"`))
	c.expect(true, "reply_to_task", `{"ref":"`+ref+`","text":"it's fine\nmerge"}`, "cannot ask the person", `factory -F 'shop' 'task' 'reply' '`+ref+`' 'it'\''s fine`)
	c.expect(true, "move_task", `{"ref":"`+ref+`","stage":"done"}`, "nothing was done")
	c.expect(true, "control_factory", `{"action":"halt"}`, "nothing was done")
	c.expect(false, "show_task", `{"ref":"`+ref+`"}`, `"stage":"approval"`)
}

func TestOperatorChecksItsArguments(t *testing.T) {
	writeOperatorFactory(t)
	c := startOperator(t, elicits, "accept")
	c.expect(true, "submit_tasks", `{"factory":"other","tasks":[{"title":"A"}]}`, "choose one of: shop")
	c.expect(true, "submit_tasks", `{"tasks":[]}`, "tasks is empty")
	c.expect(true, "submit_tasks", `{"tasks":[{"title":"A","labels":["merge"]}]}`, `unknown field "labels"`)
	c.expect(true, "list_tasks", `{"factory":"other"}`, "choose one of: shop")
	c.expect(true, "control_factory", `{"action":"undeploy"}`, "unknown action")
	text := c.expect(false, "submit_tasks", `{"tasks":[{"title":"First","key":"a"},{"title":"Then","blocked_by":["a"]}]}`, "First", "Then")
	c.expect(false, "show_task", `{"ref":"`+createdRef(t, text)+`"}`, `"blockers":[{"id":`)
}

// A watch that waits must not keep the other tools from answering.
func TestOperatorWatchWaitsBesideOtherCalls(t *testing.T) {
	writeOperatorFactory(t)
	c := startOperator(t, elicits, "accept")
	c.expect(false, "submit_tasks", `{"tasks":[{"title":"Waits","stage":"questions"}]}`, `"warning":"the tasks are created, but the factory is stopped`)
	c.expect(false, "watch", `{}`, `"kind":"factory_stopped"`, `"kind":"needs_person"`)
	watch := c.send("tools/call", `{"name":"watch","arguments":{}}`)
	c.expect(false, "list_tasks", `{}`, `"title":"Waits"`, "it is stopped")
	c.write(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":` + jsonInt(watch) + `}}`)
	// The cursor is free again once the cancelled watch is gone.
	createdRef(t, c.expect(false, "submit_tasks", `{"tasks":[{"title":"Asks","stage":"questions"}]}`, `"ref"`))
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		text, failed := c.tool("watch", `{}`)
		if !failed {
			if !strings.Contains(text, `"kind":"needs_person"`) || !strings.Contains(text, `"title":"Asks"`) {
				t.Fatalf("watch: %s", text)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("watch: %s", text)
		}
	}
}

func jsonInt(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestOperatorIsNotForAnAgentInARun(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	app, err := cli.NewApp(strings.NewReader(""), io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FACTORY_RUN_ID", "run-1")
	if err := app.Run(context.Background(), []string{"mcp", "--operator"}); err == nil || !strings.Contains(err.Error(), "an agent in a run") {
		t.Fatalf("got %v", err)
	}
}
