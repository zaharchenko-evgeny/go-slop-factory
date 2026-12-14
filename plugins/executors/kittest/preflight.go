package kittest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
)

// preflightShell records the scripts an executor runs in a target and answers them, so a case can
// check the preflight before the agent and make one of its steps fail.
type preflightShell struct {
	mu      sync.Mutex
	scripts []string
	answer  func(script string) (string, error)
}

func (p *preflightShell) run(_ string, script string) (string, error) {
	p.mu.Lock()
	p.scripts = append(p.scripts, script)
	answer := p.answer
	p.mu.Unlock()
	if answer == nil {
		return "", nil
	}
	return answer(script)
}

func (p *preflightShell) recorded() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.scripts...)
}

// preflightScripts returns the positions of the setup and binary-check scripts, or -1.
func preflightScripts(scripts []string) (setup, check int) {
	setup, check = -1, -1
	for i, s := range scripts {
		switch {
		case setup < 0 && strings.Contains(s, "setup"):
			setup = i
		case check < 0 && strings.Contains(s, "command -v "):
			check = i
		}
	}
	return setup, check
}

// preflightInstallsTools checks the run's tools are installed in the target before the agent CLI
// is checked.
func (cs containerSuite) preflightInstallsTools(t *testing.T) {
	ctx, h, shell := cs.ctx, cs.new(t, ""), &preflightShell{}
	h.SetShell(shell.run)
	sp := ContainerSpec(t, h.Executor.Name(), "r1", "t1")
	ws, err := h.Executor.Prepare(ctx, sp)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = h.Executor.Teardown(context.Background(), "r1") }()
	cmd := h.RunCmd()
	if _, err := h.Executor.Start(ctx, ws, cmd); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cs.collect(t, h, ws)
	scripts := shell.recorded()
	setup, check := preflightScripts(scripts)
	if setup < 0 || check < 0 || setup > check {
		t.Fatalf("scripts = %q, want a setup script before the binary check", scripts)
	}
	for _, want := range []string{"setup", "--env", "main", "--role", "dev", "--agent", "dev", "/opt/factory/tools"} {
		if !strings.Contains(scripts[setup], want) {
			t.Errorf("setup script lacks %q: %s", want, scripts[setup])
		}
	}
	if !strings.Contains(scripts[check], cmd.Binary) {
		t.Errorf("binary check lacks %q: %s", cmd.Binary, scripts[check])
	}
}

// preflightMissingBinary checks a missing agent CLI fails the run with the binary, the image or
// template, and the executor.
func (cs containerSuite) preflightMissingBinary(t *testing.T) {
	ctx, h := cs.ctx, cs.new(t, "")
	h.SetShell(func(_ string, script string) (string, error) {
		if strings.Contains(script, "command -v ") {
			return "", errors.New("exit status 1")
		}
		return "", nil
	})
	ws, err := h.Executor.Prepare(ctx, ContainerSpec(t, h.Executor.Name(), "r1", "t1"))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = h.Executor.Teardown(context.Background(), "r1") }()
	cmd := h.RunCmd()
	_, err = h.Executor.Start(ctx, ws, cmd)
	if err == nil {
		t.Fatal("Start with a missing agent binary must fail")
	}
	for _, want := range []string{cmd.Binary, h.Image, h.Executor.Name()} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

// preflightNoNetwork checks a target with no network fails by tool name instead of trying to
// download a missing tool.
func (cs containerSuite) preflightNoNetwork(t *testing.T) {
	ctx, h := cs.ctx, cs.new(t, "")
	shell := &preflightShell{answer: func(script string) (string, error) {
		// setup can only name the missing tool when the executor asks it not to install
		if strings.Contains(script, "setup") && strings.Contains(script, "--offline") {
			return "", errors.New("setup: network mode none and tool ripgrep is missing from this target")
		}
		return "", nil
	}}
	h.SetShell(shell.run)
	sp := ContainerSpec(t, h.Executor.Name(), "r1", "t1")
	sp.Environment.Network = core.NetworkPolicy{Mode: "none"}
	ws, err := h.Executor.Prepare(ctx, sp)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = h.Executor.Teardown(context.Background(), "r1") }()
	_, err = h.Executor.Start(ctx, ws, h.RunCmd())
	if err == nil || !strings.Contains(err.Error(), "ripgrep") {
		t.Fatalf("Start with no network and a missing tool = %v, want a failure naming the tool", err)
	}
	if setup, _ := preflightScripts(shell.recorded()); setup < 0 {
		t.Fatal("the executor ran no setup script")
	}
}

// environmentSetupScript checks the environment's setup script runs in the target after the
// checkout, so the warm-up sees every repository, and before the agent CLI check.
func (cs containerSuite) environmentSetupScript(t *testing.T) {
	ctx, h, shell := cs.ctx, cs.new(t, ""), &preflightShell{}
	h.SetShell(shell.run)
	sp := ContainerSpec(t, h.Executor.Name(), "r1", "t1")
	p := filepath.Join(sp.DefinitionDir, "scripts", "setup.sh")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("go mod download\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sp.Environment.Setup = "scripts/setup.sh"
	ws, err := h.Executor.Prepare(ctx, sp)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = h.Executor.Teardown(context.Background(), "r1") }()
	if _, err := h.Executor.Start(ctx, ws, h.RunCmd()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cs.collect(t, h, ws)

	scripts := shell.recorded()
	checkout, envSetup, check := -1, -1, -1
	for i, s := range scripts {
		switch {
		case checkout < 0 && strings.Contains(s, "git -C "):
			checkout = i
		case envSetup < 0 && strings.Contains(s, "scripts/setup.sh"):
			envSetup = i
		case check < 0 && strings.Contains(s, "command -v "):
			check = i
		}
	}
	if checkout < 0 || envSetup < 0 || check < 0 {
		t.Fatalf("scripts = %q, want a checkout, the setup script %s and the binary check", scripts, sp.Environment.Setup)
	}
	if envSetup < checkout {
		t.Fatalf("the setup script ran before the checkout: %q", scripts)
	}
	if envSetup > check {
		t.Fatalf("the setup script ran after the binary check: %q", scripts)
	}
	if !strings.Contains(scripts[envSetup], common.ContainerWorkspaceRoot) || !strings.Contains(scripts[envSetup], "&& sh ") {
		t.Fatalf("setup script does not run the script in the workspace root: %s", scripts[envSetup])
	}
}

// preflightToolsPresent checks a target that already holds its tools (setup returns at once) runs
// the agent: the executor never installs anything itself.
func (cs containerSuite) preflightToolsPresent(t *testing.T) {
	ctx, h, shell := cs.ctx, cs.new(t, ""), &preflightShell{}
	h.SetShell(shell.run)
	ws, err := h.Executor.Prepare(ctx, ContainerSpec(t, h.Executor.Name(), "r1", "t1"))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = h.Executor.Teardown(context.Background(), "r1") }()
	if _, err := h.Executor.Start(ctx, ws, h.RunCmd()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	cs.collect(t, h, ws)
	if setup, check := preflightScripts(shell.recorded()); setup < 0 || check < 0 {
		t.Fatalf("scripts = %q, want the setup and the binary check", shell.recorded())
	}
}
