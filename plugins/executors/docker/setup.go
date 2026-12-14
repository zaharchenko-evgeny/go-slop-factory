package docker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

const (
	// cacheHomeFallback gives setup.sh a writable cache when the container runs as an unmapped
	// host UID whose $HOME is unwritable (such as /), without touching any project checkout.
	cacheHomeFallback = `if [ -z "${XDG_CACHE_HOME:-}" ] && { [ -z "${HOME:-}" ] || [ ! -w "$HOME" ]; }; then XDG_CACHE_HOME=/tmp/factory-cache; export XDG_CACHE_HOME; fi`
	applySetupDirs    = `_setup_prefix=$(printf '%s\n' "$_setup_dirs" | { _p=""; while IFS= read -r _d; do [ -n "$_d" ] || continue; _p="${_p:+${_p}:}$_d"; done; printf '%s' "$_p"; }); if [ -n "$_setup_prefix" ]; then PATH="$_setup_prefix:$PATH"; fi; export PATH`
)

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// teamSetupPath returns <defDir>/setup.sh when the team checkout ships one, else "".
func teamSetupPath(defDir string) string {
	if defDir == "" {
		return ""
	}
	p := filepath.Join(defDir, runtimekit.TeamSetupScript)
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		return ""
	}
	return p
}

func (e *Executor) imageName() string {
	if e.cfg.Image != "" {
		return e.cfg.Image
	}
	return e.cfg.Dockerfile
}

func (e *Executor) binaryCheckScript(binary string) string {
	msg := fmt.Sprintf("agent CLI %s is not in container %q of executor %q", binary, e.imageName(), e.name)
	return "command -v " + shQuote(binary) + " >/dev/null 2>&1 || { echo " + shQuote(msg) + " >&2; exit 1; }"
}

// pathPrologue builds a shell PATH prologue placing binDirs first, then engineDir, then any tools
// installed under ContainerToolsRoot. It ends without a trailing semicolon for WrapPromptPre.
func pathPrologue(binDirs []string, engineDir string) string {
	parts := []string{strings.TrimSuffix(common.ToolsPathPrologue(), "; ")}
	if engineDir != "" {
		parts = append(parts, "PATH="+shQuote(engineDir)+`:"$PATH"`)
	}
	if len(binDirs) > 0 {
		parts = append(parts, "PATH="+shQuote(strings.Join(binDirs, ":"))+`:"$PATH"`)
	}
	parts = append(parts, "export PATH")
	return strings.Join(parts, "; ")
}

func teamSetupExec(spec runtimekit.WorkspaceSpec, cfg common.Config, script string) string {
	var parts []string
	if spec.EnvironmentName != "" {
		parts = append(parts, "FACTORY_ENV="+shQuote(spec.EnvironmentName))
	}
	// Skills are read in place from the read-only team checkout and run skills dir.
	parts = append(parts, "FACTORY_SKILLS_DIR=''")
	if common.NetworkMode(spec, cfg).Mode == "none" {
		parts = append(parts, "FACTORY_OFFLINE=1")
	}
	parts = append(parts, "sh", shQuote(script))
	return strings.Join(parts, " ")
}

func teamSetupCommand(spec runtimekit.WorkspaceSpec, cfg common.Config, script string) string {
	return strings.Join([]string{
		pathPrologue(nil, common.EnginePathDir(spec)),
		cacheHomeFallback,
		teamSetupExec(spec, cfg, script),
	}, "; ")
}

func parseBinDirs(out string) []string {
	var dirs []string
	for _, line := range strings.Split(out, "\n") {
		if d := strings.TrimSpace(line); d != "" {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// hostTeamSetupScript is the host-checkout container prologue when the team checkout ships
// setup.sh: it runs setup.sh, prepends its returned bin dirs to PATH, runs the environment setup
// script when declared, and checks that the agent CLI is on PATH before exec'ing the agent.
func (e *Executor) hostTeamSetupScript(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, cmd runtimekit.AgentCmd, script string) string {
	parts := []string{
		pathPrologue(nil, common.EnginePathDir(spec)),
		cacheHomeFallback,
		"_setup_dirs=$(" + teamSetupExec(spec, e.cfg.Config, script) + ") || exit 1",
		applySetupDirs,
	}
	if envSetup := common.SetupScriptPath(spec.DefinitionDir, spec); envSetup != "" {
		parts = append(parts, common.SetupScript(ws.RootDir, envSetup)+" || exit 1")
	}
	parts = append(parts, e.binaryCheckScript(cmd.Binary))
	return strings.Join(parts, "; ")
}

// runTeamPreflight runs the team checkout's setup.sh inside the container, then the environment
// setup script (when declared) and the agent CLI check with setup.sh's returned bin dirs on PATH.
// It returns the PATH prologue to apply when exec'ing the agent.
func (e *Executor) runTeamPreflight(ctx context.Context, entry common.Entry, ws runtimekit.Workspace, cmd runtimekit.AgentCmd, envFile string, envFlags []string, script string) (string, error) {
	res, err := e.dockerExecShellEnv(ctx, ws, envFile, envFlags, teamSetupCommand(entry.Spec, e.cfg.Config, script))
	if err != nil {
		return "", fmt.Errorf("team setup in container %q of executor %q: %w", e.imageName(), e.name, err)
	}
	prologue := pathPrologue(parseBinDirs(res.Stdout), common.EnginePathDir(entry.Spec))
	if envSetup := common.SetupScriptPath(entry.Spec.DefinitionDir, entry.Spec); envSetup != "" {
		if _, err := e.dockerExecShellEnv(ctx, ws, envFile, envFlags, prologue+"; "+common.SetupScript(ws.RootDir, envSetup)); err != nil {
			return "", fmt.Errorf("run the environment setup script in container %q of executor %q: %w", e.imageName(), e.name, err)
		}
	}
	if _, err := e.dockerExecShellEnv(ctx, ws, envFile, envFlags, prologue+"; "+e.binaryCheckScript(cmd.Binary)); err != nil {
		return "", fmt.Errorf("agent CLI %q is not in container %q of executor %q: %w", cmd.Binary, e.imageName(), e.name, err)
	}
	return prologue, nil
}
