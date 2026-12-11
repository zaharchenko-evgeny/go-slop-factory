package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A surface that hosts the loop in a cluster starts it there on a plain `start`; only an explicit
// --foreground runs the loop in this process, which that surface refuses outside its pod.
func TestStartOnClusterSurfaceScalesInsteadOfRunningTheLoop(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "calls.log")
	script := "#!/bin/sh\necho \"$@\" >> " + log + "\ncase \"$*\" in *'get statefulset'*) printf 0;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("POD_NAME", "")
	def := k8sDefinition(t)
	out, errOut, err := runCLI(t, "-C", def, "start")
	if err != nil {
		t.Fatalf("start: %v (%s)", err, errOut)
	}
	if !strings.Contains(out, "started demo on surface cluster") {
		t.Fatalf("out = %q", out)
	}
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(calls), "scale statefulset/factory-demo --replicas=1") {
		t.Fatalf("kubectl calls:\n%s", calls)
	}
	if _, _, err := runCLI(t, "-C", def, "start", "--foreground"); err == nil || !strings.Contains(err.Error(), "only inside its own pod") {
		t.Fatalf("start --foreground on a laptop: %v", err)
	}
}

// k8sDefinition writes a one-node factory on a kubernetes surface named cluster (namespace ns).
func k8sDefinition(t *testing.T) string {
	t.Helper()
	return writeTree(t, map[string]string{
		"factory.yaml": `name: demo
surface: cluster
trackers: {main: {adapter: sqlite, path: /var/lib/factory/demo/tasks.sqlite}}
roles: {worker: {prompt: roles/worker.md}}
agents: {worker: {role: worker, harness: shell, settings: {command: "true"}}}
environments: {main: {tracker: main}}
executors: {agents: {type: pod, image: alpine/git}}
surfaces: {cluster: {type: kubernetes, context: kind-x, namespace: ns, image: factory:dev, executor: agents}}
`,
		"roles/worker.md": "# worker\n",
		"workflow.yaml": `stages:
  final: [done]
  working: {work: {node: do, timeout: 30m}}
nodes:
  do:
    agent: worker
    environment: main
    on: [stage.changed]
    when: 'task.stage == "work"'
    outcomes: {done: {do: [{stage.set: done}]}}
`,
	})
}
