package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeKubectl logs every call to the returned file. A running pod answers the readiness probe; a
// forwarded command prints "remote: <args>" and exits with 3 when its args hold "tick".
func fakeKubectl(t *testing.T) (logFile string) {
	t.Helper()
	bin := t.TempDir()
	logFile = filepath.Join(bin, "calls.log")
	script := `#!/bin/sh
echo "$@" >> ` + logFile + `
case "$*" in
*'get pod'*) printf true;;
*' exec '*) echo "remote: $*"; case "$*" in *tick*) exit 3;; esac;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FACTORY_STATE", t.TempDir())
	return logFile
}

func TestStateCommandIsForwardedIntoThePodFromALaptop(t *testing.T) {
	logFile := fakeKubectl(t)
	t.Setenv("POD_NAME", "")
	t.Setenv("POD_NAMESPACE", "")
	def := k8sDefinition(t)

	out, errOut, err := runCLI(t, "-C", def, "--json", "task", "show", "T-1")
	if err != nil {
		t.Fatalf("task show: %v (%s)", err, errOut)
	}
	want := "remote: --context kind-x -n ns exec -i factory-demo-0 -c factory -- factory -C /etc/factory/definition --surface cluster --json task show T-1"
	if strings.TrimSpace(out) != want {
		t.Fatalf("out = %q\nwant  %q", out, want)
	}
	if _, _, err := runCLI(t, "-C", def, "tick", "--all"); exitCode(err) != 3 {
		t.Fatalf("tick err = %v, want the remote exit code 3", err)
	}
	calls, _ := os.ReadFile(logFile)
	if n := strings.Count(string(calls), " exec "); n != 2 {
		t.Fatalf("exec calls = %d, want 2:\n%s", n, calls)
	}
}

func TestStateCommandRunsInProcessInsideTheOrchestratorPod(t *testing.T) {
	logFile := fakeKubectl(t)
	t.Setenv("POD_NAME", "factory-demo-0")
	t.Setenv("POD_NAMESPACE", "ns")
	def := k8sDefinition(t)

	_, _, err := runCLI(t, "-C", def, "logs", "--daemon")
	if err == nil || !strings.Contains(err.Error(), "no daemon log") {
		t.Fatalf("want the local logs error, got %v", err)
	}
	if calls, _ := os.ReadFile(logFile); len(calls) != 0 {
		t.Fatalf("a command inside the pod must not call kubectl:\n%s", calls)
	}
}

func TestForwardToAStoppedFactoryTellsToStart(t *testing.T) {
	fakeKubectl(t)
	t.Setenv("POD_NAME", "")
	// the readiness probe prints nothing: the container is not ready
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, _, err := runCLI(t, "-C", k8sDefinition(t), "task", "list")
	if err == nil || !strings.Contains(err.Error(), "factory --surface cluster start") {
		t.Fatalf("err = %v", err)
	}
}
