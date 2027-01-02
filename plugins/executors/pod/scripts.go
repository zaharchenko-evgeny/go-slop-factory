package pod

import (
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// agentsDir holds one pid file per agent of the pod. It is on the workspace volume, which every pod has.
const agentsDir = common.ContainerWorkspaceRoot + "/.factory-agents"

func shJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = common.ShQuote(a)
	}
	return strings.Join(q, " ")
}

// runDir is the in-pod directory for the executor's own files (env, launcher, pid).
func runDir(ws runtimekit.Workspace) string {
	if ws.ConfigDir != "" {
		return ws.ConfigDir
	}
	return path.Join("/tmp", "factory-"+kubekit.DNSName(string(ws.RunID)))
}

func envPath(ws runtimekit.Workspace) string      { return path.Join(runDir(ws), "secrets.sh") }
func setupPath(ws runtimekit.Workspace) string    { return path.Join(runDir(ws), "setup-dirs") }
func launcherPath(ws runtimekit.Workspace) string { return path.Join(runDir(ws), "run.sh") }
func pidPath(ws runtimekit.Workspace) string      { return path.Join(runDir(ws), "agent.pid") }

// agentRecord names the pid file of a run where stopAgentsScript finds it without knowing the run.
func agentRecord(ws runtimekit.Workspace) string {
	return path.Join(agentsDir, kubekit.DNSName(string(ws.RunID)))
}
func logPath(ws runtimekit.Workspace) string  { return path.Join(runDir(ws), "agent.log") }
func exitPath(ws runtimekit.Workspace) string { return path.Join(runDir(ws), "exit") }

// envScript renders env as export lines. Values are single-quoted, so they may hold any byte
// but NUL, and the file is the only place a secret is written: never a command line.
func envScript(env map[string]string) ([]byte, error) {
	keys := make([]string, 0, len(env))
	for k := range env {
		if !validEnvName(k) {
			return nil, fmt.Errorf("invalid environment variable name %q", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "export %s=%s\n", k, common.ShQuote(env[k]))
	}
	return []byte(b.String()), nil
}

func validEnvName(s string) bool {
	return regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(s)
}

// sourceEnv makes a script read the run's env file when it exists.
func sourceEnv(ws runtimekit.Workspace) string {
	return fmt.Sprintf("if [ -f %[1]s ]; then . %[1]s; fi\n", common.ShQuote(envPath(ws)))
}

// sourceSetupPath puts the bin dirs team setup.sh printed first on PATH when present.
func sourceSetupPath(ws runtimekit.Workspace) string {
	return fmt.Sprintf("if [ -f %[1]s ]; then _setup_dirs=$(cat %[1]s); %[2]sfi\n", common.ShQuote(setupPath(ws)), common.ApplyBinDirs)
}

// teamCacheDir returns a writable default XDG_CACHE_HOME inside the pod. Using StateDir keeps
// engine and tool caches off a read-only root filesystem and shares them across reused pod runs.
func teamCacheDir(spec runtimekit.WorkspaceSpec) string {
	if spec.StateDir != "" {
		return path.Join(spec.StateDir, ".cache")
	}
	return ""
}

// teamSetupScript runs the mounted definition's setup.sh inside the existing agent container and
// writes the bin directories it prints to setupPath(ws), which the later shells read. Linking
// $_cache/factory/tools to common.ContainerToolsRoot shares pre-baked tool image markers and the
// writable tools volume.
func teamSetupScript(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, offline bool) string {
	var b strings.Builder
	b.WriteString("#op:team-setup\nset -e\n")
	b.WriteString(sourceEnv(ws))
	if cache := teamCacheDir(spec); cache != "" {
		fmt.Fprintf(&b, "if [ -z \"${XDG_CACHE_HOME:-}\" ]; then XDG_CACHE_HOME=%s; fi\n", common.ShQuote(cache))
	}
	b.WriteString(common.CacheHomeFallback + "\n")
	b.WriteString("_cache=\"${XDG_CACHE_HOME:-$HOME/.cache}\"\n")
	b.WriteString("mkdir -p \"$_cache/factory\"\n")
	fmt.Fprintf(&b, "if [ ! -e \"$_cache/factory/tools\" ] && [ ! -L \"$_cache/factory/tools\" ] && [ -d %[1]s ]; then ln -s %[1]s \"$_cache/factory/tools\"; fi\n", common.ShQuote(common.ContainerToolsRoot))
	script := path.Join(kubekit.DefinitionDir, runtimekit.TeamSetupScript)
	fmt.Fprintf(&b, "_setup_dirs=$(XDG_CACHE_HOME=\"$_cache\" %s)\n", common.TeamSetupCommand(script, spec.EnvironmentName, offline))
	fmt.Fprintf(&b, "printf '%%s\\n' \"$_setup_dirs\" > %s\n", common.ShQuote(setupPath(ws)))
	return b.String()
}

// launcher is run.sh: it runs the agent with output in agent.log and publishes the exit code
// in exit only after the log is complete.
func launcher(ws runtimekit.Workspace, workDir string, argv []string, withFactoryBin bool) []byte {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString(sourceEnv(ws))
	b.WriteString(pathScript(ws, withFactoryBin))
	fmt.Fprintf(&b, "( cd %s && exec %s ) > %s 2>&1 < /dev/null\n", common.ShQuote(workDir), shJoin(argv), common.ShQuote(logPath(ws)))
	fmt.Fprintf(&b, "code=$?; rm -f %s\n", common.ShQuote(agentRecord(ws)))
	fmt.Fprintf(&b, "echo $code > %[1]s && mv %[1]s %[2]s\n", common.ShQuote(exitPath(ws)+".tmp"), common.ShQuote(exitPath(ws)))
	return []byte(b.String())
}

// pathScript sets the PATH of the agent: the installed tools, and the factory binary of the run.
func pathScript(ws runtimekit.Workspace, withFactoryBin bool) string {
	s := common.ToolsPathPrologue() + sourceSetupPath(ws)
	if withFactoryBin {
		s += fmt.Sprintf("PATH=%s:\"$PATH\"; ", common.ShQuote(factoryBinDir))
	}
	return s + common.ExportPath + "\n"
}

// launchScript starts the launcher detached, in its own session when setsid exists, so the
// agent outlives the exec stream and Stop can signal its whole group.
func launchScript(ws runtimekit.Workspace) string {
	return fmt.Sprintf(`#op:launch
rm -f %[1]s %[4]s
if command -v setsid >/dev/null 2>&1; then setsid sh %[2]s </dev/null >/dev/null 2>&1 &
else sh %[2]s </dev/null >/dev/null 2>&1 &
fi
echo $! > %[3]s
mkdir -p %[5]s && echo $! > %[6]s
`, common.ShQuote(exitPath(ws)), common.ShQuote(launcherPath(ws)), common.ShQuote(pidPath(ws)), common.ShQuote(exitPath(ws)+".tmp"),
		common.ShQuote(agentsDir), common.ShQuote(agentRecord(ws)))
}

// killAgent is the shell function that ends the process group of an agent.
const killAgent = `kill_agent() {
  kill -TERM -- "-$1" 2>/dev/null || kill -TERM "$1" 2>/dev/null || true
  i=0
  while kill -0 -- "-$1" 2>/dev/null && [ "$i" -lt 5 ]; do sleep 1; i=$((i+1)); done
  kill -KILL -- "-$1" 2>/dev/null || true
}
`

// stopAgentsScript ends every agent still running in the pod, such as one whose orchestrator crashed.
func stopAgentsScript(dir string) string {
	return fmt.Sprintf(`#op:stop-agents
%[1]sfor f in %[2]s/*; do
  [ -f "$f" ] || continue
  pid=$(cat "$f")
  if [ -n "$pid" ]; then kill_agent "$pid"; fi
  rm -f "$f"
done
`, killAgent, common.ShQuote(dir))
}

// stopScript terminates the agent's process group and makes sure an exit file exists.
func stopScript(ws runtimekit.Workspace) string {
	return fmt.Sprintf(`#op:stop
%[4]spid=$(cat %[1]s 2>/dev/null || true)
if [ -n "$pid" ]; then kill_agent "$pid"; fi
rm -f %[5]s
if [ ! -f %[2]s ]; then echo 143 > %[3]s && mv %[3]s %[2]s; fi
`, common.ShQuote(pidPath(ws)), common.ShQuote(exitPath(ws)), common.ShQuote(exitPath(ws)+".tmp"), killAgent, common.ShQuote(agentRecord(ws)))
}

// followScript prints agent.log from byte offset off, then keeps printing what is appended until
// the exit file exists and the log is drained. It ends by itself, so no idle stream is left open.
func followScript(ws runtimekit.Workspace, off int64) string {
	return fmt.Sprintf(`#op:follow
log=%s; ex=%s; off=%d
while :; do
  fin=0; [ -f "$ex" ] && fin=1
  sz=$(wc -c < "$log" 2>/dev/null || echo 0)
  if [ "$sz" -gt "$off" ]; then tail -c +$((off+1)) "$log" | head -c $((sz-off)); off=$sz; fi
  [ "$fin" = 1 ] && exit 0
  sleep 1
done
`, common.ShQuote(logPath(ws)), common.ShQuote(exitPath(ws)), off)
}

// mkdirScript creates the run's directories.
func mkdirScript(ws runtimekit.Workspace) string {
	dirs := []string{runDir(ws), ws.ConfigDir, ws.SkillsDir}
	var q []string
	seen := map[string]bool{}
	for _, d := range dirs {
		if d != "" && !seen[d] {
			seen[d] = true
			q = append(q, common.ShQuote(d))
		}
	}
	return fmt.Sprintf("#op:mkdirs\nmkdir -p %s\n", strings.Join(q, " "))
}
