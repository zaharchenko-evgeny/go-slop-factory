package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// teamSetupScript returns the team checkout's setup.sh path when present as a file, else "".
func teamSetupScript(defDir string) string {
	if defDir == "" {
		return ""
	}
	p := filepath.Join(defDir, runtimekit.TeamSetupScript)
	if info, err := os.Stat(p); err == nil && !info.IsDir() {
		return p
	}
	return ""
}

// pathPrologue builds the shell prefix that puts setup.sh's bin dirs first on PATH (ahead of any
// mounted engine fallback and image tools), or falls back to common.PathPrologue when empty.
func pathPrologue(setupDirs []string, engineDir string) string {
	if len(setupDirs) == 0 {
		return common.PathPrologue(engineDir)
	}
	var b strings.Builder
	if engineDir != "" {
		b.WriteString(common.PathPrologue(engineDir))
	}
	b.WriteString("PATH=")
	for i, d := range setupDirs {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(shQuote(d))
	}
	b.WriteString(`:"$PATH"; `)
	b.WriteString(common.ExportPath)
	return b.String()
}

func teamSetupCommand(spec runtimekit.WorkspaceSpec, cmd runtimekit.AgentCmd, script string, offline bool) string {
	var b strings.Builder
	if dir := common.EnginePathDir(spec); dir != "" {
		fmt.Fprintf(&b, `PATH=%s:"$PATH" `, shQuote(dir))
	}
	envName := spec.EnvironmentName
	if envName == "" {
		envName = cmd.Env["FACTORY_ENV"]
	}
	if envName != "" {
		fmt.Fprintf(&b, "FACTORY_ENV=%s ", shQuote(envName))
	}
	// Skills are read in place, so team setup materializes none.
	b.WriteString("FACTORY_SKILLS_DIR='' ")
	if offline {
		b.WriteString("FACTORY_OFFLINE=1 ")
	}
	fmt.Fprintf(&b, "sh %s", shQuote(script))
	return b.String()
}

func (e *Executor) targetImage() string {
	if e.cfg.Template != "" {
		return e.cfg.Template
	}
	return e.cfg.Dockerfile
}

// prepareRun runs the team's setup.sh inside the microVM when present in DefinitionDir, falling
// back to the shared Preflight when absent.
func (e *Executor) prepareRun(ctx context.Context, spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, cmd runtimekit.AgentCmd, envFile string, envFlags []string) ([]string, error) {
	script := teamSetupScript(spec.DefinitionDir)
	if script == "" {
		return nil, e.Preflight(ctx, ws, cmd)
	}
	return e.runTeamSetup(ctx, spec, ws, cmd, envFile, envFlags, script)
}

func (e *Executor) runTeamSetup(ctx context.Context, spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, cmd runtimekit.AgentCmd, envFile string, envFlags []string, script string) ([]string, error) {
	offline := common.NetworkMode(spec, e.cfg.Config).Mode == "none"
	res, err := e.execShellEnv(ctx, ws, envFile, envFlags, teamSetupCommand(spec, cmd, script, offline))
	if err != nil {
		if msg := strings.TrimSpace(res.Stderr); msg != "" && !strings.Contains(err.Error(), msg) {
			return nil, fmt.Errorf("team setup in sandbox %q of executor %q: %w: %s", e.targetImage(), e.name, err, msg)
		}
		return nil, fmt.Errorf("team setup in sandbox %q of executor %q: %w", e.targetImage(), e.name, err)
	}
	var dirs []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		if d := strings.TrimSpace(line); d != "" {
			dirs = append(dirs, d)
		}
	}
	prologue := pathPrologue(dirs, common.EnginePathDir(spec))
	if p := common.SetupScriptPath(spec.DefinitionDir, spec); p != "" && filepath.Clean(p) != filepath.Clean(script) {
		if _, err := e.execShellEnv(ctx, ws, envFile, envFlags, prologue+common.SetupScript(ws.RootDir, p)); err != nil {
			return nil, fmt.Errorf("run the environment setup script in sandbox %q of executor %q: %w", e.targetImage(), e.name, err)
		}
	}
	checkMsg := fmt.Sprintf("agent CLI %s is not in sandbox %q of executor %q", cmd.Binary, e.targetImage(), e.name)
	check := prologue + "command -v " + shQuote(cmd.Binary) + " >/dev/null 2>&1 || { echo " + shQuote(checkMsg) + " >&2; exit 1; }"
	if _, err := e.execShellEnv(ctx, ws, "", nil, check); err != nil {
		return nil, fmt.Errorf("agent CLI %q is not in sandbox %q of executor %q: %w", cmd.Binary, e.targetImage(), e.name, err)
	}
	return dirs, nil
}

// execCommandArgs builds the command argv after the sandbox target name in `sbx exec`,
// sourcing envFile when set and applying setupDirs/pathDir first on PATH.
func execCommandArgs(cmd runtimekit.AgentCmd, envFile string, setupDirs []string, pathDir string) []string {
	prologue := pathPrologue(setupDirs, pathDir)
	if envFile != "" {
		tail := `exec "$@"`
		if cmd.PromptFile != "" {
			tail = `exec "$@" < "$p"`
		}
		if prologue != "" {
			tail = "{ " + prologue + tail + "; }"
		}
		if cmd.PromptFile != "" {
			out := []string{"sh", "-c", `e="$1"; p="$2"; shift 2; . "$e" && ` + tail, "sh", envFile, cmd.PromptFile, cmd.Binary}
			return append(out, cmd.Args...)
		}
		out := []string{"sh", "-c", `e="$1"; shift; . "$e" && ` + tail, "sh", envFile, cmd.Binary}
		return append(out, cmd.Args...)
	}
	if len(setupDirs) == 0 {
		return common.WrapPrompt(cmd, pathDir)
	}
	if cmd.PromptFile == "" {
		out := []string{"sh", "-c", prologue + `exec "$0" "$@"`, cmd.Binary}
		return append(out, cmd.Args...)
	}
	out := []string{"sh", "-c", prologue + `exec "$@" < "$0"`, cmd.PromptFile, cmd.Binary}
	return append(out, cmd.Args...)
}
