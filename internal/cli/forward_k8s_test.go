package cli_test

import (
	"encoding/json"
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

func TestDescribeReportsRemoteOnlyForARemoteSurface(t *testing.T) {
	t.Setenv("FACTORY_NODE", "")
	t.Setenv("FACTORY_DIR", "")
	type caps struct {
		Capabilities map[string]bool `json:"capabilities"`
	}
	read := func(args ...string) map[string]bool {
		t.Helper()
		out, errOut, err := runCLI(t, args...)
		if err != nil {
			t.Fatalf("describe: %v (%s)", err, errOut)
		}
		var d caps
		if err := json.Unmarshal([]byte(out), &d); err != nil {
			t.Fatalf("describe output is not JSON: %v\n%s", err, out)
		}
		return d.Capabilities
	}
	k := read("-C", k8sDefinition(t), "--json", "describe")
	for _, name := range []string{"remote", "executor", "journal", "halt", "followup", "exec"} {
		if !k[name] {
			t.Errorf("kubernetes capabilities.%s = false, want true: %v", name, k)
		}
	}
	local := read("-C", validateDef(t, "http://127.0.0.1:1", closerNode), "--surface", "local", "--json", "describe")
	if local["remote"] || !local["executor"] {
		t.Errorf("local capabilities = %v, want remote false and executor true", local)
	}
}

func TestTaskOpenAndHandbackAreRefusedOnARemoteSurface(t *testing.T) {
	logFile := fakeKubectl(t)
	t.Setenv("POD_NAME", "")
	def := k8sDefinition(t)
	for _, verb := range []string{"open", "handback"} {
		_, _, err := runCLI(t, "-C", def, "task", verb, "T-1")
		if err == nil || !strings.Contains(err.Error(), "task followup") {
			t.Errorf("task %s: err = %v, want a refusal that names task followup", verb, err)
		}
	}
	if calls, _ := os.ReadFile(logFile); len(calls) != 0 {
		t.Fatalf("a refused checkout must not call kubectl:\n%s", calls)
	}
}

func TestOverviewRowsOfARemoteFactoryComeFromForwardedCalls(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
case "$*" in
*'get statefulset'*) echo '{"spec":{"replicas":1},"status":{"readyReplicas":1}}';;
*'get pod'*) printf true;;
*'--json status'*) echo '{"surface":"cluster","deployed":true,"running":true,"active_runs":2}';;
*'--json task list'*) echo '{"stages":[{"stage":"work","kind":"working","tasks":[{"tracker":"main","id":"T-1","title":"t"}]}],"total":1,"overdue":0,"errors":[]}';;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("POD_NAME", "")
	out, errOut, err := runCLI(t, "-C", k8sDefinition(t), "--json", "overview")
	if err != nil {
		t.Fatalf("overview: %v (%s)", err, errOut)
	}
	var ov struct {
		Factories []struct {
			Name   string
			Status struct {
				Running    bool `json:"running"`
				ActiveRuns int  `json:"active_runs"`
			}
			Tasks struct{ Total int }
			Error string
		}
	}
	if err := json.Unmarshal([]byte(out), &ov); err != nil || len(ov.Factories) != 1 {
		t.Fatalf("overview = %v\n%s", err, out)
	}
	f := ov.Factories[0]
	if f.Error != "" || !f.Status.Running || f.Status.ActiveRuns != 2 || f.Tasks.Total != 1 {
		t.Fatalf("row = %+v", f)
	}
}

func TestUIOnARemoteSurfacePortForwardsInsteadOfServingLocally(t *testing.T) {
	logFile := fakeKubectl(t)
	t.Setenv("POD_NAME", "")
	out, errOut, err := runCLI(t, "-C", k8sDefinition(t), "ui", "--addr", "127.0.0.1:9100")
	if err != nil {
		t.Fatalf("ui: %v (%s)", err, errOut)
	}
	if !strings.Contains(out, "http://127.0.0.1:9100") {
		t.Fatalf("out = %q", out)
	}
	calls, _ := os.ReadFile(logFile)
	if !strings.Contains(string(calls), "port-forward --address 127.0.0.1 pod/factory-demo-0 9100:8765") {
		t.Fatalf("kubectl calls:\n%s", calls)
	}
}
