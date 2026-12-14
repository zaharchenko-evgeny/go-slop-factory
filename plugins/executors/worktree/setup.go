package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// pathMeta is the Workspace.Meta key holding the run's PATH prefix: the engine dir, then the bin
// dirs team setup printed, then the run's tool bin dirs.
const pathMeta = "worktree.path"

// prepareHost readies a host run after its checkout: it links the running engine into the run's
// bin dir, runs the team checkout's setup.sh, installs the run's tools in the host tool cache, then
// runs the environment setup script with all of them first on PATH. It returns that PATH prefix.
func (e *Executor) prepareHost(ctx context.Context, spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace) (string, error) {
	engineDir, err := linkEngine(ws)
	if err != nil {
		return "", err
	}
	dirs, err := e.installTools(ctx, spec, ws, engineDir)
	if err != nil {
		return "", err
	}
	prefix := common.PrependPath(engineDir, strings.Join(dirs, string(os.PathListSeparator)))
	if p := common.TeamEnvSetupPath(spec.DefinitionDir, spec); p != "" {
		cmd := exec.CommandContext(ctx, "sh", p)
		cmd.Dir = ws.RootDir
		cmd.Env = append(os.Environ(), "PATH="+common.PrependPath(prefix, os.Getenv("PATH")))
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("environment setup script %s: %w: %s", p, err, strings.TrimSpace(string(out)))
		}
	}
	return prefix, nil
}

// linkEngine links the running binary into the run's config dir, so the agent calls the same engine
// build the orchestrator runs, and returns that dir, or "" when the run has no config dir.
func linkEngine(ws runtimekit.Workspace) (string, error) {
	if ws.ConfigDir == "" {
		return "", nil
	}
	binDir := filepath.Join(ws.ConfigDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", fmt.Errorf("engine bin dir: %w", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("engine binary: %w", err)
	}
	link := filepath.Join(binDir, "factory")
	if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("engine link: %w", err)
	}
	if err := os.Symlink(exe, link); err != nil {
		return "", fmt.Errorf("engine link: %w", err)
	}
	return binDir, nil
}

// installTools returns the bin dirs team setup printed, then the run's own tools from the host tool
// cache. A script tool runs in the run's workspace, so a dirty definition checkout cannot fail the run.
func (e *Executor) installTools(ctx context.Context, spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, engineDir string) ([]string, error) {
	e.toolsMu.Lock()
	defer e.toolsMu.Unlock()
	dirs, err := runTeamSetup(ctx, spec, engineDir)
	if err != nil {
		return nil, fmt.Errorf("team setup: %w", err)
	}
	var tools []runtimekit.Tool
	if spec.Resolved != nil {
		tools = spec.Resolved.Tools
	}
	bins, err := runtimekit.EnsureTools(ctx, statekit.NewStateDirAt(spec.StateDir, spec.FactoryName).ToolsDir(), tools, ws.WorkDir)
	if err != nil {
		return nil, fmt.Errorf("install tools: %w", err)
	}
	return append(dirs, bins...), nil
}

// runTeamSetup runs the team checkout's setup.sh, when it ships one, and returns the bin dirs it
// prints. It runs in the team checkout with the run's engine dir ahead of the host PATH, so a
// definition that pins no engine sets up with this engine and never with a host `factory`.
func runTeamSetup(ctx context.Context, spec runtimekit.WorkspaceSpec, engineDir string) ([]string, error) {
	script := common.TeamSetupPath(spec.DefinitionDir)
	if script == "" {
		return nil, nil
	}
	script, err := filepath.Abs(script)
	if err != nil {
		return nil, fmt.Errorf("resolve team setup %q: %w", script, err)
	}
	cmd := exec.CommandContext(ctx, "sh", script)
	cmd.Dir = filepath.Dir(script)
	// the host checkout has no network policy to enforce, so setup.sh never runs offline here
	cmd.Env = append(os.Environ(), common.TeamSetupEnv(spec.EnvironmentName, false)...)
	cmd.Env = append(cmd.Env, "PATH="+common.PrependPath(engineDir, os.Getenv("PATH")))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%s: %w: %s", script, err, strings.TrimSpace(stderr.String()))
	}
	return common.ParseBinDirs(stdout.String()), nil
}
