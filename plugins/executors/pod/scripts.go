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

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func shJoin(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shQuote(a)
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
func launcherPath(ws runtimekit.Workspace) string { return path.Join(runDir(ws), "run.sh") }
func pidPath(ws runtimekit.Workspace) string      { return path.Join(runDir(ws), "agent.pid") }
func logPath(ws runtimekit.Workspace) string      { return path.Join(ws.OutDir, "agent.log") }
func exitPath(ws runtimekit.Workspace) string     { return path.Join(ws.OutDir, "exit") }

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
		fmt.Fprintf(&b, "export %s=%s\n", k, shQuote(env[k]))
	}
	return []byte(b.String()), nil
}

func validEnvName(s string) bool {
	return regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(s)
}

// sourceEnv makes a script read the run's env file when it exists.
func sourceEnv(ws runtimekit.Workspace) string {
	return fmt.Sprintf("if [ -f %[1]s ]; then . %[1]s; fi\n", shQuote(envPath(ws)))
}

// launcher is run.sh: it runs the agent with output in agent.log and publishes the exit code
// in OutDir/exit only after the log is complete.
func launcher(ws runtimekit.Workspace, workDir string, argv []string, withFactoryBin bool) []byte {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString(sourceEnv(ws))
	b.WriteString(common.ToolsPathPrologue())
	if withFactoryBin {
		fmt.Fprintf(&b, "PATH=%s:\"$PATH\"; ", shQuote(factoryBinDir))
	}
	b.WriteString(common.ExportPath + "\n")
	fmt.Fprintf(&b, "( cd %s && exec %s ) > %s 2>&1 < /dev/null\n", shQuote(workDir), shJoin(argv), shQuote(logPath(ws)))
	fmt.Fprintf(&b, "echo $? > %[1]s && mv %[1]s %[2]s\n", shQuote(exitPath(ws)+".tmp"), shQuote(exitPath(ws)))
	return []byte(b.String())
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
`, shQuote(exitPath(ws)), shQuote(launcherPath(ws)), shQuote(pidPath(ws)), shQuote(exitPath(ws)+".tmp"))
}

// stopScript terminates the agent's process group and makes sure an exit file exists.
func stopScript(ws runtimekit.Workspace) string {
	return fmt.Sprintf(`#op:stop
pid=$(cat %[1]s 2>/dev/null || true)
if [ -n "$pid" ]; then
  kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
  i=0
  while kill -0 -- "-$pid" 2>/dev/null && [ "$i" -lt 5 ]; do sleep 1; i=$((i+1)); done
  kill -KILL -- "-$pid" 2>/dev/null || true
fi
if [ ! -f %[2]s ]; then echo 143 > %[3]s && mv %[3]s %[2]s; fi
`, shQuote(pidPath(ws)), shQuote(exitPath(ws)), shQuote(exitPath(ws)+".tmp"))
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
`, shQuote(logPath(ws)), shQuote(exitPath(ws)), off)
}

// mkdirScript creates the run's directories; OutDir is world-writable so an agent running as
// another user can still write its outcome.
func mkdirScript(ws runtimekit.Workspace) string {
	dirs := []string{ws.OutDir, runDir(ws), ws.ConfigDir, ws.SkillsDir}
	var q []string
	seen := map[string]bool{}
	for _, d := range dirs {
		if d != "" && !seen[d] {
			seen[d] = true
			q = append(q, shQuote(d))
		}
	}
	return fmt.Sprintf("#op:mkdirs\nmkdir -p %s && chmod 0777 %s\n", strings.Join(q, " "), shQuote(ws.OutDir))
}
