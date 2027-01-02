package cli_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

const versionedWorkflow = `
stages:
  final: [done]
  waiting:
    hold: { wait: "false" }
  working:
    work: { node: do, timeout: 30m }
nodes:
  do:
    agent: worker
    on: [stage.changed]
    when: 'task.stage == "work"'
    output: read-only
    outcomes:
      done: { do: [{ stage.set: done }] }
`

// versionedFactory is a local factory with a daemon that a test starts and stops.
type versionedFactory struct {
	t   *testing.T
	dir string
}

func newVersionedFactory(t *testing.T, surface string) *versionedFactory {
	t.Helper()
	t.Setenv("FACTORY_STATE", t.TempDir())
	dir := writeTree(t, map[string]string{
		"factory.yaml": `name: versioned
trackers: {md: {adapter: markdown, path: tasks}}
roles: {worker: {prompt: worker.md}}
agents: {worker: {role: worker, harness: shell, settings: {command: "factory outcome done"}}}
environments: {main: {tracker: md}}
surfaces: {local: {type: local, poll_interval: 50ms` + surface + `}}
`,
		"worker.md":     "# worker\n",
		"workflow.yaml": versionedWorkflow,
		"tasks/T-1.md":  "---\nid: T-1\ntitle: Held\nstage: hold\n---\nBody\n",
	})
	return &versionedFactory{t: t, dir: dir}
}

func (f *versionedFactory) run(args ...string) string {
	f.t.Helper()
	out, errOut, err := runCLI(f.t, append([]string{"-C", f.dir}, args...)...)
	if err != nil {
		f.t.Fatalf("factory %v: %v\n%s%s", args, err, out, errOut)
	}
	return out + errOut
}

func (f *versionedFactory) write(name, text string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

// start runs the daemon in this process until the test or stop ends it. log is what it printed on stderr.
func (f *versionedFactory) start() (stop func(), log func() string) {
	f.t.Helper()
	var out, errBuf syncBuffer
	app, err := cli.NewApp(strings.NewReader(""), &out, &errBuf)
	if err != nil {
		f.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done, began := make(chan error, 1), time.Now()
	go func() { done <- app.Run(ctx, []string{"-C", f.dir, "start", "--plain"}) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			f.t.Errorf("start: %v", err)
		}
	})
	f.t.Cleanup(stop)
	f.wait("the daemon to start", func() bool {
		return f.state().Since.After(began)
	})
	return stop, errBuf.String
}

func (f *versionedFactory) stateDir() *statekit.StateDir {
	f.t.Helper()
	sd, err := statekit.NewStateDir("versioned")
	if err != nil {
		f.t.Fatal(err)
	}
	return sd
}

func (f *versionedFactory) state() statekit.VersionState {
	f.t.Helper()
	st, err := f.stateDir().ReadVersion()
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

func (f *versionedFactory) wait(what string, cond func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.t.Fatalf("gave up waiting for %s; state %+v", what, f.state())
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestDeployHandsTheNewVersionToTheRunningDaemon(t *testing.T) {
	f := newVersionedFactory(t, "")
	f.start()
	first := f.state().Version
	if out := f.run("status"); !strings.Contains(out, "version="+first) || strings.Contains(out, "definition=") {
		t.Fatalf("status = %s", out)
	}
	f.write("workflow.yaml", strings.Replace(versionedWorkflow, `    hold: { wait: "false" }`, "    hold: { wait: \"false\" }\n    later: { wait: \"false\" }", 1))
	if out := f.run("status"); !strings.Contains(out, "definition=changed") || f.state().Version != first {
		t.Fatalf("an edit applied itself or is not reported: %s", out)
	}
	if out := f.run("deploy"); !strings.Contains(out, "changes to version files-") {
		t.Fatalf("deploy = %s", out)
	}
	f.wait("the new version", func() bool { return f.state().Version != first })
	if out := f.run("status"); strings.Contains(out, "definition=") {
		t.Fatalf("status after the deploy = %s", out)
	}
	f.run("task", "stage", "T-1", "later") // a stage of the new version only
}

func TestAStageWithTasksCannotBeDeployedAway(t *testing.T) {
	f := newVersionedFactory(t, "")
	stop, _ := f.start()
	f.write("workflow.yaml", strings.Replace(versionedWorkflow, "  waiting:\n    hold: { wait: \"false\" }\n", "", 1))
	for _, args := range [][]string{{"deploy"}, {"deploy", "--plan"}} {
		if _, _, err := runCLI(t, append([]string{"-C", f.dir}, args...)...); err == nil || !strings.Contains(err.Error(), "hold: md:T-1") {
			t.Fatalf("%v = %v", args, err)
		}
	}
	if out, _, err := runCLI(t, "-C", f.dir, "doctor"); err == nil || !strings.Contains(out, "hold: md:T-1") {
		t.Fatalf("doctor = %v\n%s", err, out)
	}
	stop()
	_, log := f.start() // a start goes on, because a stopped factory helps nobody
	if !strings.Contains(log(), "hold: md:T-1") {
		t.Fatalf("the start does not warn: %s", log())
	}
}

func TestCommandsUseTheRunningVersionWhenTheFilesAreBroken(t *testing.T) {
	f := newVersionedFactory(t, "")
	f.start()
	f.write("factory.yaml", "name: versioned\ntrackers: [\n")
	if out := f.run("task", "list"); !strings.Contains(out, "T-1") {
		t.Fatalf("task list = %s", out)
	}
	if out := f.run("status"); !strings.Contains(out, "running=true") || !strings.Contains(out, "definition=invalid") {
		t.Fatalf("status = %s", out)
	}
}

func TestDaemonFollowsABranch(t *testing.T) {
	f := newVersionedFactory(t, ", follow: main")
	work := f.dir
	origin := kittest.BareRepo(t, t.TempDir(), "team")
	kittest.Git(t, work, "init", "-q", "-b", "main")
	kittest.Git(t, work, "remote", "add", "origin", origin)
	f.write(".gitignore", "tasks/\n")
	push := func(msg string) string {
		kittest.Git(t, work, "add", "-A")
		kittest.Git(t, work, "commit", "-q", "-m", msg)
		kittest.Git(t, work, "push", "-q", "-f", "origin", "HEAD:main")
		return strings.TrimSpace(kittest.Git(t, work, "rev-parse", "--short=12", "HEAD"))
	}
	one := push("one")
	stop, _ := f.start()
	if got := f.state().Version; got != one {
		t.Fatalf("version = %s, want %s", got, one)
	}
	f.write("worker.md", "# better worker\n")
	two := push("two")
	f.wait("the merged version", func() bool { return f.state().Version == two })
	if out := f.run("status"); !strings.Contains(out, "version="+two) || !strings.Contains(out, "follows=main") {
		t.Fatalf("status = %s", out)
	}

	good, err := os.ReadFile(filepath.Join(work, "workflow.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	f.write("workflow.yaml", "stages: [\n")
	push("broken")
	f.wait("the refusal", func() bool { return f.state().Refused != nil })
	if out := f.run("status"); f.state().Version != two || !strings.Contains(out, "update=failed") {
		t.Fatalf("status = %s", out)
	}
	stop()
	stop, log := f.start() // the branch is still broken
	if f.state().Version != two || !strings.Contains(log(), "start on version "+two) {
		t.Fatalf("version = %s, log = %s", f.state().Version, log())
	}
	f.write("workflow.yaml", string(good))
	f.write("worker.md", "# fixed\n")
	three := push("fixed")
	f.wait("the fixed version", func() bool { return f.state().Version == three && f.state().Refused == nil })
	stop()
}

// The pod still runs the old version, so it lists the tasks of the stage that the new one drops.
func TestDeployToAClusterRefusesToRemoveAStageWithTasks(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "calls.log")
	script := `#!/bin/sh
echo "$@" >> ` + log + `
case "$*" in
*'get statefulset'*) echo '{"spec":{"replicas":1},"status":{"readyReplicas":1}}';;
*'get pod'*) printf true;;
*'--json status'*) echo '{"surface":"cluster","deployed":true,"running":true}';;
*'--json task list'*) echo '{"stages":[{"stage":"gone","kind":"waiting","tasks":[{"tracker":"main","id":"T-1","title":"t"}]}],"total":1}';;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "kubectl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("POD_NAME", "")
	_, _, err := runCLI(t, "-C", k8sDefinition(t), "deploy")
	if err == nil || !strings.Contains(err.Error(), "gone: main:T-1") {
		t.Fatalf("deploy = %v", err)
	}
	if out, _, err := runCLI(t, "-C", k8sDefinition(t), "doctor"); err == nil || !strings.Contains(out, "gone: main:T-1") {
		t.Fatalf("doctor = %v\n%s", err, out)
	}
	if calls, _ := os.ReadFile(log); strings.Contains(string(calls), "apply") {
		t.Fatalf("the cluster changed:\n%s", calls)
	}
}
