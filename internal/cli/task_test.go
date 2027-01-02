package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/workspacekit"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func makeBareRepo(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	bare := filepath.Join(tmp, "origin.git")
	work := filepath.Join(tmp, "seed")
	runGit(t, tmp, "init", "--bare", bare)
	runGit(t, tmp, "clone", bare, work)
	runGit(t, work, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, "add", "README.md")
	runGit(t, work, "commit", "-m", "init")
	runGit(t, work, "push", "-u", "origin", "main")
	runGit(t, bare, "symbolic-ref", "HEAD", "refs/heads/main")
	return bare
}

func execCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	if os.Getenv("FACTORY_STATE") == "" {
		t.Setenv("FACTORY_STATE", t.TempDir())
	}
	t.Setenv("FACTORY_RUN_ID", "")
	t.Setenv("FACTORY_NODE", "")
	var stdout, stderr bytes.Buffer
	app, err := cli.NewApp(strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	err = app.Run(context.Background(), args)
	return stdout.String(), stderr.String(), err
}

func writeLocalDBFactory(t *testing.T, dir, repoURL string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Intentionally omit `trackers:` to verify default local SQLite DB fallback.
	factoryYAML := `name: demo-local
surface: local
models:
  default: claude-sonnet-5-5
defaults:
  model: default
  harness: pi
roles:
  dev:
    description: dev role
    prompt: roles/dev.md
agents:
  dev:
    role: dev
    model: default
environments:
  main:
    repos:
      - { name: app, url: "` + repoURL + `", branch: main, write: true }
surfaces:
  local:
    type: local
    executor: worktree
executors:
  worktree:
    type: worktree
`
	workflowYAML := `stages:
  final: [done]
  waiting:
    blocked:
      wait: 'task.last_human_comment_after_bot'
  working:
    in-dev:
      node: implement
      timeout: 30m
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    output: create-pr
    outcomes:
      done:
        do: [{ stage.set: done }]
      blocked:
        do: [{ stage.set: blocked }]
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "dev.md"), []byte("Do the task.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTaskLifecycleOverviewAndLocalWork(t *testing.T) {
	stateRoot := t.TempDir()
	t.Setenv("FACTORY_STATE", stateRoot)

	bare := makeBareRepo(t)
	defDir := filepath.Join(t.TempDir(), "demo-factory")
	writeLocalDBFactory(t, defDir, bare)

	// Deploy registers the factory automatically.
	if out, errOut, err := execCLI(t, "-C", defDir, "--json", "deploy"); err != nil {
		t.Fatalf("deploy failed: %v\nstdout: %s\nstderr: %s", err, out, errOut)
	}

	// Registry lists the deployed factory.
	out, _, err := execCLI(t, "--json", "registry", "list")
	if err != nil {
		t.Fatalf("registry list: %v", err)
	}
	if !strings.Contains(out, "demo-local") {
		t.Fatalf("expected demo-local in registry list, got:\n%s", out)
	}

	// Submit single task into default local SQLite DB (no external tracker configured).
	out, errOut, err := execCLI(t, "-C", defDir, "--json", "task", "submit", "--title", "Add health check", "--body", "Expose /healthz")
	if err != nil {
		t.Fatalf("task submit failed: %v\nstderr: %s", err, errOut)
	}
	var sub cli.SubmitResult
	if err := json.Unmarshal([]byte(out), &sub); err != nil {
		t.Fatalf("unmarshal submit: %v\n%s", err, out)
	}
	if len(sub.Created) != 1 || sub.Created[0].Tracker != "local" || sub.Created[0].ID != "T-1" || sub.Created[0].Stage != "in-dev" {
		t.Fatalf("unexpected submit result: %+v", sub.Created)
	}

	// Submit multiple tasks via --batch.
	batchPath := filepath.Join(t.TempDir(), "batch.json")
	batchPayload := `[{"title":"Task two","body":"Second"},{"title":"Task three","labels":["p1"]}]`
	if err := os.WriteFile(batchPath, []byte(batchPayload), 0o644); err != nil {
		t.Fatal(err)
	}
	out, errOut, err = execCLI(t, "-C", defDir, "--json", "task", "submit", "--batch", batchPath)
	if err != nil {
		t.Fatalf("batch submit failed: %v\nstderr: %s", err, errOut)
	}
	var batchRes cli.SubmitResult
	if err := json.Unmarshal([]byte(out), &batchRes); err != nil {
		t.Fatalf("unmarshal batch submit: %v", err)
	}
	if len(batchRes.Created) != 2 || batchRes.Created[0].ID != "T-2" || batchRes.Created[1].ID != "T-3" {
		t.Fatalf("unexpected batch result: %+v", batchRes.Created)
	}

	// Overview aggregates across registered factories without HTTP.
	out, errOut, err = execCLI(t, "--json", "overview")
	if err != nil {
		t.Fatalf("overview failed: %v\nstderr: %s", err, errOut)
	}
	var ov ui.Overview
	if err := json.Unmarshal([]byte(out), &ov); err != nil {
		t.Fatalf("unmarshal overview: %v\n%s", err, out)
	}
	if len(ov.Factories) != 1 || ov.Factories[0].Name != "demo-local" || ov.Factories[0].Tasks.Total != 3 || !ov.Factories[0].Status.Deployed {
		t.Fatalf("unexpected overview: %+v", ov)
	}

	// Attach existing task with a stage update.
	out, errOut, err = execCLI(t, "-C", defDir, "--json", "task", "attach", "T-2", "--stage", "blocked")
	if err != nil {
		t.Fatalf("task attach failed: %v\nstderr: %s", err, errOut)
	}
	var attached core.TaskFacts
	if err := json.Unmarshal([]byte(out), &attached); err != nil {
		t.Fatalf("unmarshal attach: %v", err)
	}
	if attached.ID != "T-2" || attached.Stage != "blocked" {
		t.Fatalf("unexpected attached facts: %+v", attached)
	}

	// List tasks filtered by stage.
	out, _, err = execCLI(t, "-C", defDir, "--json", "task", "list", "--stage", "blocked")
	if err != nil {
		t.Fatalf("task list failed: %v", err)
	}
	var listRes ui.TasksInfo
	if err := json.Unmarshal([]byte(out), &listRes); err != nil {
		t.Fatalf("unmarshal task list: %v", err)
	}
	if listRes.Total != 1 {
		t.Fatalf("expected 1 blocked task, got %+v", listRes)
	}

	// Open T-1 locally -> persistent worktree + lease + eligible node & outcomes.
	out, errOut, err = execCLI(t, "-C", defDir, "--json", "task", "open", "T-1")
	if err != nil {
		t.Fatalf("task open failed: %v\nstderr: %s", err, errOut)
	}
	var opened cli.LocalCheckout
	if err := json.Unmarshal([]byte(out), &opened); err != nil {
		t.Fatalf("unmarshal open: %v\n%s", err, out)
	}
	if opened.WorkDir == "" || opened.Branch == "" || opened.EligibleNode != "implement" || len(opened.Outcomes) != 2 {
		t.Fatalf("unexpected opened checkout: %+v", opened)
	}
	// Re-opening the same task is idempotent and returns the same worktree.
	out2, _, err := execCLI(t, "-C", defDir, "--json", "task", "open", "T-1")
	if err != nil {
		t.Fatalf("idempotent re-open failed: %v", err)
	}
	var opened2 cli.LocalCheckout
	if err := json.Unmarshal([]byte(out2), &opened2); err != nil {
		t.Fatal(err)
	}
	if opened2.WorkDir != opened.WorkDir {
		t.Fatalf("re-open workdir changed: %s vs %s", opened.WorkDir, opened2.WorkDir)
	}

	// Show task reports branch and work_dir.
	out, _, err = execCLI(t, "-C", defDir, "--json", "task", "show", "T-1")
	if err != nil {
		t.Fatalf("task show failed: %v", err)
	}
	var shown cli.TaskShowView
	if err := json.Unmarshal([]byte(out), &shown); err != nil {
		t.Fatal(err)
	}
	if shown.WorkDir != opened.WorkDir || shown.Branch != opened.Branch {
		t.Fatalf("unexpected task show: %+v", shown)
	}

	// Commit work inside the local checkout, then hand back with --push and --outcome done.
	if err := os.WriteFile(filepath.Join(opened.WorkDir, "health.txt"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, opened.WorkDir, "add", "health.txt")
	runGit(t, opened.WorkDir, "commit", "-m", "add health")

	out, errOut, err = execCLI(t, "-C", defDir, "--json", "task", "handback", "T-1", "--push", "--outcome", "done", "--note", "implemented locally")
	if err != nil {
		t.Fatalf("task handback failed: %v\nstderr: %s", err, errOut)
	}
	var hb cli.HandbackResult
	if err := json.Unmarshal([]byte(out), &hb); err != nil {
		t.Fatalf("unmarshal handback: %v\n%s", err, out)
	}
	if !hb.Released || !hb.Pushed || hb.HeadSHA == "" || hb.Tick == nil {
		t.Fatalf("unexpected handback result: %+v", hb)
	}

	// Verify branch was pushed to origin and T-1 transitioned to done.
	remoteHead := runGit(t, bare, "rev-parse", "refs/heads/"+opened.Branch)
	if remoteHead != hb.HeadSHA {
		t.Fatalf("expected origin branch %s at %s, got %s", opened.Branch, hb.HeadSHA, remoteHead)
	}
	out, _, err = execCLI(t, "-C", defDir, "--json", "task", "show", "T-1")
	if err != nil {
		t.Fatalf("task show after handback: %v", err)
	}
	var shownAfter cli.TaskShowView
	if err := json.Unmarshal([]byte(out), &shownAfter); err != nil {
		t.Fatal(err)
	}
	if shownAfter.Task.Stage != "done" {
		t.Fatalf("expected T-1 stage done after handback, got %q", shownAfter.Task.Stage)
	}
}

func TestLocalLeaseAndHandbackLifecycle(t *testing.T) {
	stateRoot := t.TempDir()
	t.Setenv("FACTORY_STATE", stateRoot)

	bare := makeBareRepo(t)
	defDir := filepath.Join(t.TempDir(), "git-def")
	if err := os.MkdirAll(defDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, defDir, "init")
	runGit(t, defDir, "remote", "add", "origin", "https://example.com/org/factory-def.git")
	writeLocalDBFactory(t, defDir, bare)

	if _, errOut, err := execCLI(t, "-C", defDir, "--json", "task", "submit", "--title", "Pre-deploy task"); err != nil {
		t.Fatalf("submit before deploy: %v\n%s", err, errOut)
	}

	// Opening a task before first deploy must not block a subsequent deploy with the git origin owner.
	out, errOut, err := execCLI(t, "-C", defDir, "--json", "task", "open", "T-1")
	if err != nil {
		t.Fatalf("open before deploy: %v\n%s", err, errOut)
	}
	var opened cli.LocalCheckout
	if err := json.Unmarshal([]byte(out), &opened); err != nil {
		t.Fatal(err)
	}
	wipFile := filepath.Join(opened.WorkDir, "wip.txt")
	if err := os.WriteFile(wipFile, []byte("uncommitted human work\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, errOut, err := execCLI(t, "-C", defDir, "--json", "deploy"); err != nil {
		t.Fatalf("deploy after pre-deploy open failed: %v\n%s", err, errOut)
	}

	// Changing the environment's repo list while leased must not wipe wip.txt on re-open.
	extraRepo := makeBareRepo(t)
	rawCfg, err := os.ReadFile(filepath.Join(defDir, "factory.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	updatedCfg := strings.Replace(
		string(rawCfg),
		"write: true }",
		"write: true }\n      - { name: docs, url: \""+extraRepo+"\", branch: main }",
		1,
	)
	if err := os.WriteFile(filepath.Join(defDir, "factory.yaml"), []byte(updatedCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errOut, err := execCLI(t, "-C", defDir, "--json", "task", "open", "T-1"); err != nil {
		t.Fatalf("re-open after repo list change failed: %v\n%s", err, errOut)
	}
	if data, err := os.ReadFile(wipFile); err != nil || string(data) != "uncommitted human work\n" {
		t.Fatalf("re-open wiped wip.txt after repo list change: err=%v data=%q", err, string(data))
	}

	// Handback with an invalid outcome must fail before releasing the lease.
	if _, _, err := execCLI(t, "-C", defDir, "--json", "task", "handback", "T-1", "--outcome", "bogus"); err == nil {
		t.Fatal("expected invalid outcome handback to fail")
	}
	if _, err := os.Stat(wipFile); err != nil {
		t.Fatalf("wip.txt missing after rejected handback: %v", err)
	}

	// Undeploy without --purge must preserve actively leased local checkouts.
	if _, errOut, err := execCLI(t, "-C", defDir, "undeploy"); err != nil {
		t.Fatalf("undeploy failed: %v\n%s", err, errOut)
	}
	if data, err := os.ReadFile(wipFile); err != nil || string(data) != "uncommitted human work\n" {
		t.Fatalf("local checkout wip.txt destroyed by undeploy: err=%v data=%q", err, string(data))
	}

	// Re-deploy and hand back with uncommitted wip.txt: branch lock must be released while wip.txt survives.
	if _, errOut, err := execCLI(t, "-C", defDir, "--json", "deploy"); err != nil {
		t.Fatalf("re-deploy failed: %v\n%s", err, errOut)
	}
	hbOut, errOut, err := execCLI(t, "-C", defDir, "--json", "task", "handback", "T-1")
	if err != nil {
		t.Fatalf("handback 1 failed: %v\n%s", err, errOut)
	}
	var hb cli.HandbackResult
	if err := json.Unmarshal([]byte(hbOut), &hb); err != nil {
		t.Fatal(err)
	}
	if !hb.Released {
		t.Fatalf("expected Released=true on first handback, got %+v", hb)
	}
	if data, err := os.ReadFile(wipFile); err != nil || string(data) != "uncommitted human work\n" {
		t.Fatalf("dirty handback should preserve wip.txt while detaching HEAD: err=%v data=%q", err, string(data))
	}

	// Verify an automated daemon run can now check out the task branch without a git worktree conflict.
	sd, err := statekit.NewStateDir("demo-local")
	if err != nil {
		t.Fatal(err)
	}
	wm := workspacekit.New(sd, "")
	def, err := core.LoadDefinition(defDir)
	if err != nil {
		t.Fatal(err)
	}
	daemonWS, err := wm.Prepare(context.Background(), runtimekit.WorkspaceSpec{
		FactoryName: "demo-local",
		RunID:       "run-after-handback",
		Environment: def.Factory.Environments["main"],
		Branch:      opened.Branch,
	})
	if err != nil {
		t.Fatalf("daemon Prepare failed on task branch after handback: %v", err)
	}
	_ = wm.Teardown(context.Background(), daemonWS)

	// Second handback without an active lease must report Released=false.
	hbOut2, _, err := execCLI(t, "-C", defDir, "--json", "task", "handback", "T-1")
	if err != nil {
		t.Fatalf("handback 2 failed: %v", err)
	}
	var hb2 cli.HandbackResult
	if err := json.Unmarshal([]byte(hbOut2), &hb2); err != nil {
		t.Fatal(err)
	}
	if hb2.Released {
		t.Fatalf("expected Released=false when no lease active, got %+v", hb2)
	}

	// Reopening the same task after handback must succeed with a fresh lease ID.
	reopenOut, errOut, err := execCLI(t, "-C", defDir, "--json", "task", "open", "T-1")
	if err != nil {
		t.Fatalf("reopen after handback failed: %v\n%s", err, errOut)
	}
	var reopened cli.LocalCheckout
	if err := json.Unmarshal([]byte(reopenOut), &reopened); err != nil {
		t.Fatal(err)
	}
	if reopened.LeaseID == "" || reopened.LeaseID == opened.LeaseID {
		t.Fatalf("expected fresh lease ID on reopen, old=%q new=%q", opened.LeaseID, reopened.LeaseID)
	}
}

func TestTaskReplyWakesWaitingStage(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	bare := makeBareRepo(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `name: reply-local
owner: evgenii
surface: local
models:
  default: claude-sonnet-5-5
defaults:
  model: default
  harness: pi
roles:
  dev:
    prompt: roles/dev.md
agents:
  dev:
    role: dev
environments:
  main:
    repos:
      - name: app
        url: ` + bare + `
        branch: main
        write: true
surfaces:
  local:
    type: local
`
	workflowYAML := `stages:
  final: [done]
  waiting:
    needs-answers:
      wait: task.last_human_comment_after_bot
  working:
    triage:
      node: work
      timeout: 30m
      evidence: 'run.outcome != ""'
rules:
  - on: [comment.by_person]
    when: 'task.stage == "needs-answers" && task.last_human_comment_after_bot'
    do:
      - stage.set: triage
nodes:
  work:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "triage"'
    outcomes:
      ask:
        do:
          - comment.put:
              body: "Which DB should I use?"
          - stage.set: needs-answers
      done:
        do:
          - stage.set: done
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles/dev.md"), []byte("implement\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, errOut, err := execCLI(t, "-C", dir, "task", "submit", "Add persistence", "--stage", "triage"); err != nil {
		t.Fatalf("submit: %v\n%s", err, errOut)
	}
	// Agent asks a question and moves the task into needs-answers.
	if _, errOut, err := execCLI(t, "-C", dir, "outcome", "ask", "--env", "main", "--task", "T-1", "--node", "work"); err != nil {
		t.Fatalf("outcome ask: %v\n%s", err, errOut)
	}

	replyOut, errOut, err := execCLI(t, "-C", dir, "--json", "task", "reply", "T-1", "Use SQLite for local mode")
	if err != nil {
		t.Fatalf("task reply: %v\n%s", err, errOut)
	}
	var res cli.ReplyResult
	if err := json.Unmarshal([]byte(replyOut), &res); err != nil {
		t.Fatalf("decode reply json: %v\n%s", err, replyOut)
	}
	if res.ID != "T-1" || res.Tick == nil {
		t.Fatalf("unexpected reply result: %+v", res)
	}

	showOut, errOut, err := execCLI(t, "-C", dir, "--json", "task", "show", "T-1")
	if err != nil {
		t.Fatalf("task show: %v\n%s", err, errOut)
	}
	var detail cli.TaskShowView
	if err := json.Unmarshal([]byte(showOut), &detail); err != nil {
		t.Fatalf("decode show json: %v\n%s", err, showOut)
	}
	if detail.Task.Stage != "triage" {
		t.Fatalf("expected stage=triage after human reply, got %q", detail.Task.Stage)
	}
	plainShow, errOut, err := execCLI(t, "-C", dir, "task", "show", "T-1")
	if err != nil {
		t.Fatalf("plain task show: %v\n%s", err, errOut)
	}
	for _, want := range []string{"Which DB should I use?", "Use SQLite for local mode"} {
		if !strings.Contains(plainShow, want) {
			t.Fatalf("plain task show missing %q:\n%s", want, plainShow)
		}
	}
}

// The diagram says where a task starts. By name the first stage would be approve.
func TestTaskSubmitStartsWhereTheDiagramDoes(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	for name, body := range map[string]string{
		"factory.yaml": `name: diagram
workflow: [workflow.yaml, p.bpmn]
trackers: { tasks: { adapter: markdown, path: tasks } }
environments: { main: { tracker: tasks } }
agents: { bot: { harness: shell, settings: { command: "true" } } }
surfaces: { local: { type: local } }
`,
		"workflow.yaml": "nodes: { plan: { agent: bot }, approve: { agent: bot } }\n",
		"p.bpmn": `<definitions xmlns="http://www.omg.org/spec/BPMN/20100524/MODEL"><process id="p">
<startEvent id="s"/><task id="plan"/><task id="approve"/><endEvent id="done"/>
<sequenceFlow id="f1" sourceRef="s" targetRef="plan"/><sequenceFlow id="f2" sourceRef="plan" targetRef="approve"/><sequenceFlow id="f3" sourceRef="approve" targetRef="done"/>
</process></definitions>`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, errOut, err := execCLI(t, "-C", dir, "task", "submit", "--title", "T")
	if err != nil || !strings.Contains(out, "(plan) T") {
		t.Fatalf("submit: %v (%s)\n%s", err, errOut, out)
	}
}

func TestTaskSubmitDefaultsToIntakeEnvironment(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	bare := makeBareRepo(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `name: multi-intake
surface: local
models:
  default: claude-sonnet-5-5
defaults:
  model: default
  harness: pi
roles:
  router:
    prompt: roles/router.md
agents:
  router:
    role: router
environments:
  alpha:
    scope: { env: alpha }
    repos:
      - { name: alpha, url: ` + bare + `, branch: main, write: true }
  intake:
    repos:
      - { name: alpha, url: ` + bare + `, branch: main }
surfaces:
  local:
    type: local
`
	workflowYAML := `stages:
  final: [done]
  working:
    triage:
      node: intake
      timeout: 30m
      evidence: 'run.outcome != ""'
nodes:
  intake:
    agent: router
    environment: intake
    on: [stage.changed]
    when: 'task.stage == "triage"'
    outcomes:
      done:
        do: [{ stage.set: done }]
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles/router.md"), []byte("route\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Submit with no --env and no --stage: must enter triage unscoped (not alpha).
	if _, errOut, err := execCLI(t, "-C", dir, "task", "submit", "Fix broken parser"); err != nil {
		t.Fatalf("submit: %v\n%s", err, errOut)
	}
	out, errOut, err := execCLI(t, "-C", dir, "--json", "task", "show", "T-1")
	if err != nil {
		t.Fatalf("show: %v\n%s", err, errOut)
	}
	var detail cli.TaskShowView
	if err := json.Unmarshal([]byte(out), &detail); err != nil {
		t.Fatalf("decode show: %v", err)
	}
	if detail.Task.Stage != "triage" {
		t.Fatalf("want stage=triage, got %q", detail.Task.Stage)
	}
	if envVal := detail.Task.Fields["env"]; envVal != "" {
		t.Fatalf("want unscoped task for intake, got env=%q", envVal)
	}
}
