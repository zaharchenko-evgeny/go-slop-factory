package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// taskSpec is one container-checkout run of a task: the per-run cfg and skills dirs sit under the
// task root that a reused task sandbox mounts once.
func taskSpec(t *testing.T, state, taskKey string, id core.RunID) runtimekit.WorkspaceSpec {
	t.Helper()
	taskRoot := filepath.Join(state, "tasks", taskKey)
	base := filepath.Join(taskRoot, "runs", string(id))
	cfg, skills := filepath.Join(base, "cfg"), filepath.Join(base, "skills")
	for _, p := range []string{cfg, skills} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return runtimekit.WorkspaceSpec{
		FactoryName: "fx", RunID: id, TaskKey: taskKey, TaskRoot: taskRoot,
		Branch: "factory/" + taskKey, StateDir: state, ConfigDir: cfg, SkillsDir: skills,
		DefinitionDir: t.TempDir(), EnvironmentName: "main", RoleName: "dev", AgentName: "dev",
		Environment: core.EnvironmentSpec{Repos: []core.RepoSpec{
			{Name: "app", URL: "https://example.com/app.git", Branch: "main", Write: true},
		}},
	}
}

// preflightScripts returns the tools setup script and the agent CLI check the executor ran in the
// microVM, failing the test for any other call that did not run there.
func preflightScripts(t *testing.T, calls [][]string, name string, skip func([]string) bool) (setup, check string) {
	t.Helper()
	for _, c := range calls {
		if skip(c) {
			continue
		}
		if c[1] != name || c[2] != "sh" || c[3] != "-c" {
			t.Fatalf("a step ran outside microVM %s: %q", name, c)
		}
		switch script := c[len(c)-1]; {
		case strings.Contains(script, "setup"):
			setup = script
		case strings.Contains(script, "command -v "):
			check = script
		}
	}
	return setup, check
}

// TestPreflightAndAgentRunInsideTheMicroVM pins that a no-network run takes its tools from the
// staged template and that every setup step runs through `sbx exec` in the microVM, not on the host.
func TestPreflightAndAgentRunInsideTheMicroVM(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{}
	e := newExec(t, Config{Template: "tmpl", Config: common.Config{Checkout: "container", Reuse: true}}, f)
	sp := taskSpec(t, t.TempDir(), "t-1", "run-1")
	sp.EngineBinary = "/host/factory"
	sp.Environment.Network = core.NetworkPolicy{Mode: "none"}
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = e.Teardown(context.Background(), ws.RunID) }()
	cmd := runtimekit.AgentCmd{Binary: "pi", Args: []string{"-p"}, PromptFile: filepath.Join(ws.ConfigDir, "prompt.md")}
	if _, err := e.Start(ctx, ws, cmd); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if out, err := e.Collect(ctx, ws); err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect = %+v, %v", out, err)
	}

	creates := f.find("create")
	if len(creates) != 1 {
		t.Fatalf("creates = %q, want one", creates)
	}
	create := strings.Join(creates[0], " ")
	for _, want := range []string{
		"--template tmpl", "--deny-network **",
		common.ContainerToolsRoot, sp.EngineBinary + ":" + common.EngineBinPath + ":ro",
	} {
		if !strings.Contains(create, want) {
			t.Errorf("create lacks %q: %s", want, create)
		}
	}
	if strings.Contains(create, "--pull") || len(f.find("policy allow")) != 0 {
		t.Errorf("a no-network run must not pull or reach the network: %s", create)
	}

	setup, check := preflightScripts(t, f.find("exec"), "factory-fx-task-t-1", isAgentExec)
	if setup == "" || check == "" {
		t.Fatalf("setup = %q, check = %q; want both in the microVM", setup, check)
	}
	for _, want := range []string{common.EngineBinPath, "'setup'", "'--env' 'main'", common.ContainerToolsRoot, "'--offline'"} {
		if !strings.Contains(setup, want) {
			t.Errorf("setup lacks %q: %s", want, setup)
		}
	}
	if !strings.HasPrefix(check, common.ToolsPathPrologue()) || !strings.Contains(check, cmd.Binary) {
		t.Errorf("check = %q, want the tools on PATH first and %q named", check, cmd.Binary)
	}

	var agent []string
	for _, c := range f.find("exec") {
		if isAgentExec(c) {
			agent = c
		}
	}
	if agent == nil || agent[3] != "factory-fx-task-t-1" {
		t.Fatalf("agent exec = %q, want one in the task microVM", agent)
	}
	line := strings.Join(agent, " ")
	for _, want := range []string{common.ToolsPathPrologue(), `PATH=/opt/factory/bin:"$PATH"`, cmd.PromptFile} {
		if !strings.Contains(line, want) {
			t.Errorf("agent exec lacks %q: %s", want, line)
		}
	}
}

// TestNoNetworkWithoutTheToolFailsInside pins that a tool the staged template does not carry is
// named from inside the microVM instead of being downloaded.
func TestNoNetworkWithoutTheToolFailsInside(t *testing.T) {
	ctx := context.Background()
	f := &fakeSBX{}
	e := newExec(t, Config{Template: "tmpl", Config: common.Config{Checkout: "container", Reuse: true}}, f)
	f.setFn(func(_ context.Context, args []string) (Result, error) {
		if args[0] == "exec" && !isAgentExec(args) && strings.Contains(args[len(args)-1], "setup") {
			return Result{ExitCode: 1}, errors.New("setup: network mode none and tool ripgrep is missing from this target")
		}
		return Result{}, nil
	})
	sp := taskSpec(t, t.TempDir(), "t-1", "run-1")
	sp.Environment.Network = core.NetworkPolicy{Mode: "none"}
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = e.Teardown(context.Background(), ws.RunID) }()
	_, err = e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "pi"})
	if err == nil || !strings.Contains(err.Error(), "ripgrep") {
		t.Fatalf("Start = %v, want a failure naming the missing tool", err)
	}
	for _, c := range f.find("exec") {
		if isAgentExec(c) {
			t.Fatalf("the agent started without its tools: %q", c)
		}
	}
}

// TestReusedSandboxKeepsEachNodesContextApart runs two nodes of one task in one reused microVM and
// checks that the second node gets only its own prompt and environment, and that each node's output
// stays its own.
func TestReusedSandboxKeepsEachNodesContextApart(t *testing.T) {
	ctx := context.Background()
	output := map[core.RunID]string{"run-1": "node one wrote the fix", "run-2": "node two read the diff"}
	var names []string
	f := &fakeSBX{}
	f.fn = func(_ context.Context, args []string) (Result, error) {
		switch args[0] {
		case "ls":
			return Result{Stdout: strings.Join(names, "\n")}, nil
		case "create":
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--name" {
					names = append(names, args[i+1])
				}
			}
		case "exec":
			if isAgentExec(args) {
				line := strings.Join(args, " ")
				for id, out := range output {
					if strings.Contains(line, string(id)) {
						return Result{Stdout: out}, nil
					}
				}
			}
		}
		return Result{}, nil
	}
	e := newExec(t, Config{Template: "tmpl", Config: common.Config{Checkout: "container", Reuse: true}}, f)
	state := t.TempDir()
	node := func(id core.RunID, env map[string]string) runtimekit.Workspace {
		t.Helper()
		ws, err := e.Prepare(ctx, taskSpec(t, state, "t-1", id))
		if err != nil {
			t.Fatalf("Prepare %s: %v", id, err)
		}
		prompt := filepath.Join(ws.ConfigDir, "prompt.md")
		if err := os.WriteFile(prompt, []byte("prompt for "+string(id)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "pi", PromptFile: prompt, Env: env}); err != nil {
			t.Fatalf("Start %s: %v", id, err)
		}
		if out, err := e.Collect(ctx, ws); err != nil || out.Stdout != output[id] {
			t.Fatalf("Collect %s = %+v, %v; want %q", id, out, err, output[id])
		}
		if err := e.Teardown(ctx, id); err != nil {
			t.Fatalf("Teardown %s: %v", id, err)
		}
		return ws
	}
	ws1 := node("run-1", map[string]string{"FACTORY_NODE": "one"})
	ws2 := node("run-2", nil)

	if creates := f.find("create"); len(creates) != 1 || !strings.Contains(strings.Join(creates[0], " "), "factory-fx-task-t-1") {
		t.Fatalf("creates = %q, want one task sandbox", creates)
	}
	env1 := filepath.Join(ws1.ConfigDir, "env.sh")
	prompt1 := filepath.Join(ws1.ConfigDir, "prompt.md")
	prompt2 := filepath.Join(ws2.ConfigDir, "prompt.md")
	seen := map[core.RunID]bool{}
	for _, c := range f.find("exec") {
		if !isAgentExec(c) {
			continue
		}
		if c[3] != "factory-fx-task-t-1" {
			t.Fatalf("agent ran outside the reused microVM: %q", c)
		}
		line := strings.Join(c, " ")
		switch {
		case strings.Contains(line, "run-1"):
			seen["run-1"] = true
			if !strings.Contains(line, env1) || !strings.Contains(line, prompt1) {
				t.Errorf("node one lacks its own env.sh or prompt: %s", line)
			}
			if strings.Contains(line, "run-2") {
				t.Errorf("node one names node two's files: %s", line)
			}
		case strings.Contains(line, "run-2"):
			seen["run-2"] = true
			if !strings.Contains(line, prompt2) {
				t.Errorf("node two lacks its own prompt: %s", line)
			}
			for _, leak := range []string{"run-1", env1, "FACTORY_NODE"} {
				if strings.Contains(line, leak) {
					t.Errorf("node two inherited node one's %q: %s", leak, line)
				}
			}
		default:
			t.Errorf("an agent exec names no run: %q", c)
		}
	}
	if !seen["run-1"] || !seen["run-2"] {
		t.Fatalf("agent execs = %d nodes seen, want both", len(seen))
	}

	envData, err := os.ReadFile(env1)
	if err != nil || string(envData) != "export FACTORY_NODE='one'\n" {
		t.Fatalf("node one env.sh = %q, %v", envData, err)
	}
	if _, err := os.Stat(filepath.Join(ws2.ConfigDir, "env.sh")); !os.IsNotExist(err) {
		t.Fatalf("node two reads an env.sh: %v", err)
	}
	for id, want := range output {
		if data, err := os.ReadFile(common.LogPath(state, id)); err != nil || string(data) != want {
			t.Errorf("log of %s = %q, %v; want %q", id, data, err, want)
		}
	}
}
