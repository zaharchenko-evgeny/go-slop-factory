package common

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// A run's target is prepared one of two ways before its agent starts. When the team checkout ships
// setup.sh (TeamSetupPath), setup.sh installs the pinned engine and tools and prints their bin dirs,
// the environment setup script runs with those dirs first on PATH, and the agent CLI is checked on
// that PATH. Otherwise the preflight runs `factory setup` into ContainerToolsRoot, then the
// environment setup script, then the same check.

// ShQuote single-quotes s for a POSIX shell.
func ShQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// TeamSetupPath is <defDir>/setup.sh when the team checkout ships one as a file, else "".
func TeamSetupPath(defDir string) string {
	if defDir == "" {
		return ""
	}
	p := filepath.Join(defDir, runtimekit.TeamSetupScript)
	if info, err := os.Stat(p); err != nil || info.IsDir() {
		return ""
	}
	return p
}

// TeamSetupEnv is the environment setup.sh runs with, as KEY=VALUE entries. Skills are read in place,
// so setup.sh materializes none; offline makes it use only what its cache already holds.
func TeamSetupEnv(envName string, offline bool) []string {
	env := []string{"FACTORY_ENV=" + envName, "FACTORY_SKILLS_DIR="}
	if offline {
		env = append(env, "FACTORY_OFFLINE=1")
	}
	return env
}

// TeamSetupCommand is the shell command that runs setup.sh at script with TeamSetupEnv.
func TeamSetupCommand(script, envName string, offline bool) string {
	var parts []string
	for _, kv := range TeamSetupEnv(envName, offline) {
		k, v, _ := strings.Cut(kv, "=")
		parts = append(parts, k+"="+ShQuote(v))
	}
	return strings.Join(append(parts, "sh", ShQuote(script)), " ")
}

// CacheHomeFallback gives setup.sh a writable cache when the target runs as a user whose $HOME is
// missing or unwritable (such as an unmapped host UID with HOME=/), without touching a checkout.
const CacheHomeFallback = `if [ -z "${XDG_CACHE_HOME:-}" ] && { [ -z "${HOME:-}" ] || [ ! -w "$HOME" ]; }; then XDG_CACHE_HOME=/tmp/factory-cache; export XDG_CACHE_HOME; fi; `

// TeamEnvSetupPath is the environment setup script to run after team setup, or "" when the
// environment declares none or declares setup.sh itself, which team setup already ran.
func TeamEnvSetupPath(def string, spec runtimekit.WorkspaceSpec) string {
	p := SetupScriptPath(def, spec)
	if p == "" || filepath.Clean(p) == filepath.Join(def, runtimekit.TeamSetupScript) {
		return ""
	}
	return p
}

// ParseBinDirs returns the bin dirs setup.sh printed, one per line, in order.
func ParseBinDirs(out string) []string {
	var dirs []string
	for _, line := range strings.Split(out, "\n") {
		if d := strings.TrimSpace(line); d != "" {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// ApplyBinDirs is ParseBinDirs in the target's shell: it puts the bin dirs listed in $_setup_dirs
// first on PATH, for a target whose agent shell never hands setup.sh's output back to the executor.
const ApplyBinDirs = `_setup_prefix=$(printf '%s\n' "$_setup_dirs" | { _p=""; while read -r _d; do [ -n "$_d" ] || continue; _p="${_p:+${_p}:}$_d"; done; printf '%s' "$_p"; }); if [ -n "$_setup_prefix" ]; then PATH="$_setup_prefix:$PATH"; fi; ` + ExportPath

// PathPrologue is the shell prefix that puts dirs first on PATH, the first dir winning, ahead of
// every tool the preflight installed, or "" when no dir is set.
func PathPrologue(dirs ...string) string {
	var quoted []string
	for _, d := range dirs {
		if d != "" {
			quoted = append(quoted, ShQuote(d))
		}
	}
	if len(quoted) == 0 {
		return ""
	}
	return ToolsPathPrologue() + "PATH=" + strings.Join(quoted, ":") + `:"$PATH"; ` + ExportPath
}

// ToolsPathPrologue puts every installed tool's bin dir first on PATH. A tool's bin dir carries its
// spec hash, so the glob collects whichever version is installed.
func ToolsPathPrologue() string {
	return `for _d in ` + ContainerToolsRoot + `/*/*/bin; do [ -d "$_d" ] && PATH="$_d:$PATH"; done; `
}

// ExportPath ends a PATH prologue.
const ExportPath = "export PATH; "

// WrapPrompt builds the command line that feeds promptFile to the agent's stdin without a pipe:
// sh -c 'exec "$@" < "$0"' <promptFile> <binary> <args...>. pathDirs, when set, go first on the
// target's PATH (PathPrologue), so the mounted engine and setup.sh's tools win over the image's.
func WrapPrompt(cmd runtimekit.AgentCmd, pathDirs ...string) []string {
	return wrapPrompt(cmd, PathPrologue(pathDirs...))
}

// WrapPromptPre is WrapPrompt behind pre, a shell prologue run in the same shell before the agent
// that puts the tools it installed on PATH itself; pathDir joins PATH after it.
func WrapPromptPre(cmd runtimekit.AgentCmd, pathDir, pre string) []string {
	if pre == "" {
		return WrapPrompt(cmd, pathDir)
	}
	prologue := pre + "; "
	if pathDir != "" {
		prologue += "PATH=" + ShQuote(pathDir) + `:"$PATH"; ` + ExportPath
	}
	return wrapPrompt(cmd, prologue)
}

func wrapPrompt(cmd runtimekit.AgentCmd, prologue string) []string {
	if cmd.PromptFile == "" && prologue == "" {
		return append([]string{cmd.Binary}, cmd.Args...)
	}
	if cmd.PromptFile == "" {
		return append([]string{"sh", "-c", prologue + `exec "$0" "$@"`, cmd.Binary}, cmd.Args...)
	}
	return append([]string{"sh", "-c", prologue + `exec "$@" < "$0"`, cmd.PromptFile, cmd.Binary}, cmd.Args...)
}

// PrepareTarget prepares a run's target before its agent starts and returns the bin dirs the agent's
// PATH must lead with: team setup when the definition ships setup.sh, else Preflight, which returns
// none. Call it in Start after the checkout.
func (c *Containers) PrepareTarget(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) ([]string, error) {
	entry, ok := c.Book.Get(ws.RunID)
	if !ok {
		return nil, fmt.Errorf("prepare target: run %s was not prepared by executor %q", ws.RunID, c.Name)
	}
	spec := entry.Spec
	script := TeamSetupPath(spec.DefinitionDir)
	if script == "" {
		return nil, c.Preflight(ctx, ws, cmd)
	}
	out, err := c.Shell(ctx, ws, PathPrologue(EnginePathDir(spec))+CacheHomeFallback+c.teamSetupCommand(spec, script), true)
	if err != nil {
		return nil, fmt.Errorf("run team setup in %s %q of executor %q: %w", c.Noun, c.Image, c.Name, err)
	}
	dirs := ParseBinDirs(out)
	prologue := PathPrologue(append(slices.Clip(dirs), EnginePathDir(spec))...)
	if p := TeamEnvSetupPath(c.definitionDir(spec), spec); p != "" {
		if _, err := c.Shell(ctx, ws, prologue+SetupScript(ws.RootDir, p), true); err != nil {
			return nil, fmt.Errorf("run the environment setup script in %s %q of executor %q: %w", c.Noun, c.Image, c.Name, err)
		}
	}
	if _, err := c.Shell(ctx, ws, prologue+c.BinaryCheckScript(cmd.Binary), false); err != nil {
		return nil, fmt.Errorf("agent CLI %q is not in %s %q of executor %q: %w", cmd.Binary, c.Noun, c.Image, c.Name, err)
	}
	return dirs, nil
}

// PrepareTargetArgv is PrepareTarget for an executor that starts the agent in one shell instead of
// execing into a running target, which is docker's host checkout: the argv prepares the target,
// exits on any failed step, then runs the agent.
func (c *Containers) PrepareTargetArgv(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) []string {
	script := TeamSetupPath(spec.DefinitionDir)
	if script == "" {
		return WrapPromptPre(cmd, EnginePathDir(spec), c.PreflightScript(spec, ws, cmd))
	}
	pre := PathPrologue(EnginePathDir(spec)) + CacheHomeFallback +
		"_setup_dirs=$(" + c.teamSetupCommand(spec, script) + ") || exit 1; " + ApplyBinDirs
	if p := TeamEnvSetupPath(c.definitionDir(spec), spec); p != "" {
		pre += SetupScript(ws.RootDir, p) + " || exit 1; "
	}
	return WrapPromptPre(cmd, "", pre+c.BinaryCheckScript(cmd.Binary))
}

func (c *Containers) teamSetupCommand(spec runtimekit.WorkspaceSpec, script string) string {
	return TeamSetupCommand(script, spec.EnvironmentName, NetworkMode(spec, c.Config).Mode == "none")
}

func (c *Containers) definitionDir(spec runtimekit.WorkspaceSpec) string {
	if c.DefinitionDir != "" {
		return c.DefinitionDir
	}
	return spec.DefinitionDir
}

// Preflight installs the run's tools in the target and checks that the agent CLI is on its PATH,
// so a missing CLI fails here with the target's image instead of as a shell error at exec time.
// PrepareTarget calls it; the pod executor calls it before it applies the NetworkPolicy.
func (c *Containers) Preflight(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) error {
	entry, ok := c.Book.Get(ws.RunID)
	if !ok {
		return fmt.Errorf("preflight: run %s was not prepared by executor %q", ws.RunID, c.Name)
	}
	setup, envSetup, check, err := c.preflightScripts(entry.Spec, ws, cmd)
	if err != nil {
		return fmt.Errorf("preflight %s %q of executor %q: %w", c.Noun, c.Image, c.Name, err)
	}
	// a target with no network must already carry the tools: name what it lacks instead of
	// failing on a download
	if setup != "" {
		if _, err := c.Shell(ctx, ws, setup, false); err != nil {
			return fmt.Errorf("install tools in %s %q of executor %q: %w", c.Noun, c.Image, c.Name, err)
		}
	}
	if envSetup != "" {
		// with the run's secrets: the script installs private modules and indexes, which the same
		// script in the sandbox template bake and a host checkout already reach
		if _, err := c.Shell(ctx, ws, envSetup, true); err != nil {
			return fmt.Errorf("run the environment setup script in %s %q of executor %q: %w", c.Noun, c.Image, c.Name, err)
		}
	}
	if _, err := c.Shell(ctx, ws, ToolsPathPrologue()+check, false); err != nil {
		return fmt.Errorf("agent CLI %q is not in %s %q of executor %q: %w", cmd.Binary, c.Noun, c.Image, c.Name, err)
	}
	return nil
}

// PreflightScript is the shell Preflight would run in a target, for PrepareTargetArgv. Every step
// exits the shell on failure, so a failed install or a missing CLI never reaches the agent.
func (c *Containers) PreflightScript(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) string {
	setup, envSetup, check, err := c.preflightScripts(spec, ws, cmd)
	if err != nil {
		return "echo " + ShQuote(err.Error()) + " >&2; exit 1"
	}
	script := ""
	for _, step := range []string{setup, envSetup} {
		if step != "" {
			script += step + " || exit 1; "
		}
	}
	// the glob must follow the install, or a tool the run installs this time is not on PATH
	return script + ToolsPathPrologue() + check
}

// preflightScripts returns the tool setup script, the environment setup script and the agent CLI
// check. Installing the tools needs the engine binary as well as the definition; the environment
// setup script needs only the definition, so the two are gated apart. A declared setup script whose
// definition the target does not mount is an error, never a silent skip.
func (c *Containers) preflightScripts(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (setup, envSetup, check string, err error) {
	def := c.definitionDir(spec)
	if def != "" && (c.SetupAvailable == nil || c.SetupAvailable(spec)) {
		setup = setupToolsScript(spec, def, NetworkMode(spec, c.Config).Mode == "none")
	} else {
		c.skip.Do(func() {
			if c.Logf != nil {
				c.Logf("executor %q: a target has no engine binary or definition, so its tools are not installed; the image must carry them", c.Name)
			}
		})
	}
	check = c.BinaryCheckScript(cmd.Binary)
	p := SetupScriptPath(def, spec)
	if p == "" {
		return setup, "", check, nil
	}
	if c.DefinitionAvailable != nil && !c.DefinitionAvailable(spec) {
		return "", "", "", fmt.Errorf("the environment setup script %q cannot run: this target has no definition mounted", spec.Environment.Setup)
	}
	return setup, SetupScript(ws.RootDir, p), check, nil
}

// setupToolsScript installs the run's tools in the target under ContainerToolsRoot. It is a no-op
// when every marker exists, and offline makes setup name a missing tool instead of downloading it.
func setupToolsScript(spec runtimekit.WorkspaceSpec, def string, offline bool) string {
	args := []string{EngineBinPath, "-C", def, "setup", "--env", spec.EnvironmentName, "--root", ContainerToolsRoot}
	if spec.AgentName != "" {
		args = append(args, "--agent", spec.AgentName)
	}
	if offline {
		args = append(args, "--offline")
	}
	for i, a := range args {
		args[i] = ShQuote(a)
	}
	return strings.Join(args, " ")
}

// BinaryCheckScript fails the shell when the agent CLI is not on the PATH the agent itself will get,
// naming the binary, the target's image or template and the executor before it exits.
func (c *Containers) BinaryCheckScript(binary string) string {
	msg := fmt.Sprintf("agent CLI %s is not in %s %q of executor %q", binary, c.Noun, c.Image, c.Name)
	return "command -v " + ShQuote(binary) + " >/dev/null 2>&1 || { echo " + ShQuote(msg) + " >&2; exit 1; }"
}
