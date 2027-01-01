package pod

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// liveExecutor builds an executor against the cluster named by FACTORY_K8S_CONTEXT and skips
// the test when it is unset. Set FACTORY_K8S_IMAGE to change the agent image (needs sh, tar,
// wc, tail, head and git).
func liveExecutor(t *testing.T, wrap func(kubekit.Runner) kubekit.Runner) (*Executor, string) {
	t.Helper()
	return liveExecutorWith(t, wrap, kubekit.PodConfig{})
}

func liveExecutorWith(t *testing.T, wrap func(kubekit.Runner) kubekit.Runner, cfg kubekit.PodConfig) (*Executor, string) {
	t.Helper()
	kctx := os.Getenv("FACTORY_K8S_CONTEXT")
	if kctx == "" {
		t.Skip("FACTORY_K8S_CONTEXT is not set")
	}
	image := os.Getenv("FACTORY_K8S_IMAGE")
	if image == "" {
		image = "alpine/git"
	}
	run := kubekit.Runner(kubekit.DefaultRunner)
	if wrap != nil {
		run = wrap(run)
	}
	cfg.Context, cfg.Image = kctx, image
	e, err := NewWithRunner("it", cfg, nil, run)
	if err != nil {
		t.Fatal(err)
	}
	e.retryDelay = 200 * time.Millisecond
	return e, kctx
}

func podsWithRun(t *testing.T, kctx, id string) string {
	t.Helper()
	out, err := exec.Command("kubectl", "--context", kctx, "get", "pods", "-l", "factory.run="+id, "-o", "name").CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl get pods: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func liveRun(t *testing.T, e *Executor, id, script string) (runtimekit.Workspace, runtimekit.AgentCmd, *strings.Builder) {
	t.Helper()
	ws, err := e.Prepare(context.Background(), specFor(t, id))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Teardown(context.Background(), core.RunID(id)) })
	var seen strings.Builder
	cmd := runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", script}, Stdout: &seen}
	return ws, cmd, &seen
}

func TestLiveRunCollectsOutputAndTearsDown(t *testing.T) {
	e, kctx := liveExecutor(t, nil)
	id := fmt.Sprintf("it-ok-%d", time.Now().UnixNano())
	ws, cmd, seen := liveRun(t, e, id, "git --version; echo hello-from-pod")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := e.Start(ctx, ws, cmd); err != nil {
		t.Fatal(err)
	}
	if podsWithRun(t, kctx, id) == "" {
		t.Fatal("no pod labelled with the run while it runs")
	}
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != core.RunStateSucceeded {
		t.Fatalf("out = %+v", out)
	}
	if !strings.Contains(out.Stdout, "hello-from-pod") || !strings.Contains(seen.String(), "git version") {
		t.Fatalf("stdout = %q, sink = %q", out.Stdout, seen.String())
	}
	if err := e.Teardown(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
	if left := podsWithRun(t, kctx, id); left != "" {
		t.Fatalf("pod remains after Teardown: %s", left)
	}
}

func TestLiveCollectSurvivesKilledLogStream(t *testing.T) {
	var killed atomic.Int32
	e, kctx := liveExecutor(t, func(inner kubekit.Runner) kubekit.Runner {
		return func(ctx context.Context, c kubekit.Call) (kubekit.Result, error) {
			if strings.Contains(strings.Join(c.Args, " "), "#op:follow") && killed.Add(1) <= 2 {
				cctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond) // kills the kubectl process mid-run
				defer cancel()
				return inner(cctx, c)
			}
			return inner(ctx, c)
		}
	})
	id := fmt.Sprintf("it-kill-%d", time.Now().UnixNano())
	ws, cmd, seen := liveRun(t, e, id, "echo one; sleep 5; echo two; sleep 3; echo three")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := e.Start(ctx, ws, cmd); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != core.RunStateSucceeded {
		t.Fatalf("out = %+v", out)
	}
	if want := "one\ntwo\nthree\n"; out.Stdout != want || seen.String() != want {
		t.Fatalf("output = %q / %q, want %q (each line once)", out.Stdout, seen.String(), want)
	}
	if killed.Load() < 3 {
		t.Fatalf("follow stream was started %d times, want at least 3 (two killed)", killed.Load())
	}
	if err := e.Teardown(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
	if left := podsWithRun(t, kctx, id); left != "" {
		t.Fatalf("pod remains after Teardown: %s", left)
	}
}

func TestLiveStopCancelsAgentAndFailingAgentFails(t *testing.T) {
	e, _ := liveExecutor(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	id := fmt.Sprintf("it-stop-%d", time.Now().UnixNano())
	ws, cmd, _ := liveRun(t, e, id, "echo started; sleep 600")
	if _, err := e.Start(ctx, ws, cmd); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	if err := e.Stop(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateCancelled || !strings.Contains(out.Stdout, "started") {
		t.Fatalf("after Stop: %+v, %v", out, err)
	}

	id2 := fmt.Sprintf("it-fail-%d", time.Now().UnixNano())
	ws2, cmd2, _ := liveRun(t, e, id2, "echo boom >&2; exit 3")
	if _, err := e.Start(ctx, ws2, cmd2); err != nil {
		t.Fatal(err)
	}
	out2, err := e.Collect(ctx, ws2)
	if err != nil || out2.State != core.RunStateFailed || out2.ExitCode != 3 || !strings.Contains(out2.Stdout, "boom") {
		t.Fatalf("failing agent: %+v, %v", out2, err)
	}
}

// The cluster's CNI must enforce NetworkPolicy (kind's default kindnet does).
func TestLiveNetworkPolicyBlocksEgressUnderNone(t *testing.T) {
	const probe = "if wget -q -T 5 -O- http://1.1.1.1 >/dev/null 2>&1; then echo NET=up; else echo NET=down; fi; "
	for _, tc := range []struct{ mode, want string }{{"none", "NET=down"}, {"open", "NET=up"}} {
		t.Run(tc.mode, func(t *testing.T) {
			e, kctx := liveExecutorWith(t, nil, kubekit.PodConfig{NetworkEnforced: true})
			id := fmt.Sprintf("it-net-%s-%d", tc.mode, time.Now().UnixNano())
			sp := specFor(t, id)
			sp.Environment.Network = core.NetworkPolicy{Mode: tc.mode}
			ws, err := e.Prepare(context.Background(), sp)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = e.Teardown(context.Background(), ws.RunID) })
			cmd := runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", probe + "true"}}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if _, err := e.Start(ctx, ws, cmd); err != nil {
				t.Fatal(err)
			}
			out, err := e.Collect(ctx, ws)
			if err != nil || out.State != core.RunStateSucceeded {
				t.Fatalf("out = %+v, %v", out, err)
			}
			if !strings.Contains(out.Stdout, tc.want) {
				t.Fatalf("stdout %q, want %s", out.Stdout, tc.want)
			}
			if err := e.Teardown(ctx, ws.RunID); err != nil {
				t.Fatal(err)
			}
			left, _ := exec.Command("kubectl", "--context", kctx, "get", "networkpolicy", "-l", "factory.name=it", "-o", "name").CombinedOutput()
			if strings.Contains(string(left), podName("it", id)) {
				t.Fatalf("policy remains after Teardown: %s", left)
			}
		})
	}
}

// --- capacity: quota waits, eviction of idle task pods, fail-fast on a bad image ---

func kubectlLive(t *testing.T, kctx string, args ...string) string {
	t.Helper()
	out, err := exec.Command("kubectl", append([]string{"--context", kctx}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("kubectl %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// quotaNamespace creates a fresh namespace holding a ResourceQuota of pods: n (0 means none) and
// deletes it when the test ends.
func quotaNamespace(t *testing.T, kctx string, n int) string {
	t.Helper()
	ns := fmt.Sprintf("gsf-it-%d", time.Now().UnixNano())
	kubectlLive(t, kctx, "create", "namespace", ns)
	t.Cleanup(func() {
		_ = exec.Command("kubectl", "--context", kctx, "delete", "namespace", ns, "--wait=false", "--grace-period=1").Run()
	})
	if n > 0 {
		kubectlLive(t, kctx, "-n", ns, "create", "quota", "pods", fmt.Sprintf("--hard=pods=%d", n))
	}
	// pods are rejected until the namespace's default ServiceAccount exists
	for i := 0; i < 60; i++ {
		if exec.Command("kubectl", "--context", kctx, "-n", ns, "get", "sa", "default").Run() == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	return ns
}

type capacityEnv struct {
	e    *Executor
	kctx string
	ns   string
	mu   sync.Mutex
	logs []string
}

func (c *capacityEnv) evictions() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, l := range c.logs {
		if rest, ok := strings.CutPrefix(l, "evicted idle pod "); ok {
			out = append(out, strings.Fields(rest)[0])
		}
	}
	return out
}

func newCapacityEnv(t *testing.T, quota int, cfg kubekit.PodConfig) *capacityEnv {
	t.Helper()
	if os.Getenv("FACTORY_K8S_CONTEXT") == "" {
		t.Skip("FACTORY_K8S_CONTEXT is not set")
	}
	c := &capacityEnv{}
	c.kctx = os.Getenv("FACTORY_K8S_CONTEXT")
	c.ns = quotaNamespace(t, c.kctx, quota)
	cfg.Namespace, cfg.EvictAfterSec = c.ns, 2
	c.e, _ = liveExecutorWith(t, nil, cfg)
	c.e.logf = func(f string, a ...any) {
		c.mu.Lock()
		c.logs = append(c.logs, fmt.Sprintf(f, a...))
		c.mu.Unlock()
	}
	return c
}

// executorIn returns another executor for the namespace of c.
func executorIn(t *testing.T, c *capacityEnv, cfg kubekit.PodConfig) *Executor {
	t.Helper()
	cfg.Namespace = c.ns
	e, _ := liveExecutorWith(t, nil, cfg)
	return e
}

func (c *capacityEnv) podExists(name string) bool {
	return exec.Command("kubectl", "--context", c.kctx, "-n", c.ns, "get", "pod", name).Run() == nil
}

// taskSpec is a reusable task: reuse needs a writable repository. Set FACTORY_K8S_REPO to one the
// pods reach when they have no internet.
func taskSpec(t *testing.T, id, task string) runtimekit.WorkspaceSpec {
	url := cmp.Or(os.Getenv("FACTORY_K8S_REPO"), "https://github.com/octocat/Hello-World.git")
	sp := specFor(t, id, core.RepoSpec{Name: "hello", URL: url, Write: true})
	sp.TaskKey = task
	return sp
}

// runTask starts a run of spec with script, collects it and requires success.
func (c *capacityEnv) runTask(t *testing.T, sp runtimekit.WorkspaceSpec, script string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	ws, err := c.e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	cmd := runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", script}}
	if _, err := c.e.Start(ctx, ws, cmd); err != nil {
		t.Fatalf("start %s: %v", sp.RunID, err)
	}
	out, err := c.e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("collect %s: %+v, %v", sp.RunID, out, err)
	}
	if err := c.e.Teardown(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
}

// idleTask leaves task's pod idle: run, then StopTask.
func (c *capacityEnv) idleTask(t *testing.T, task, script string) string {
	t.Helper()
	c.runTask(t, taskSpec(t, "it-"+task+fmt.Sprint(time.Now().UnixNano()), task), script)
	if err := c.e.StopTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	pod := c.e.taskPod(task)
	if !c.podExists(pod) {
		t.Fatalf("pod %s missing after StopTask", pod)
	}
	return pod
}

func reusing() kubekit.PodConfig { return kubekit.PodConfig{Config: common.Config{Reuse: true}} }

func TestLiveQuotaEvictsOldestIdleTaskPod(t *testing.T) {
	c := newCapacityEnv(t, 2, reusing())
	podA := c.idleTask(t, "task-a", "true")
	time.Sleep(2100 * time.Millisecond) // idle stamps have one-second resolution
	podB := c.idleTask(t, "task-b", "true")

	start := time.Now()
	c.runTask(t, taskSpec(t, fmt.Sprintf("it-c-%d", time.Now().UnixNano()), "task-c"), "echo from-c")
	t.Logf("run C succeeded after %s", time.Since(start).Round(time.Second))

	ev := c.evictions()
	if len(ev) == 0 {
		t.Fatalf("no idle pod was evicted; logs: %v", c.logs)
	}
	if ev[0] != podA || c.podExists(podA) {
		t.Fatalf("oldest idle pod %s was not evicted first: evictions %v", podA, ev)
	}
	t.Logf("evicted %v; %s still exists: %v", ev, podB, c.podExists(podB))
}

func TestLiveEvictionSparesPodWithUnpushedCommits(t *testing.T) {
	c := newCapacityEnv(t, 2, reusing())
	// A is the oldest idle pod and holds a commit that exists nowhere else.
	podA := c.idleTask(t, "task-a", `cd /workspace/hello && git -c user.name=t -c user.email=t@t commit --allow-empty -qm local-only`)
	time.Sleep(2100 * time.Millisecond)
	podB := c.idleTask(t, "task-b", "true")

	c.runTask(t, taskSpec(t, fmt.Sprintf("it-c-%d", time.Now().UnixNano()), "task-c"), "echo from-c")

	if !c.podExists(podA) {
		t.Fatalf("pod %s with unpushed commits was evicted", podA)
	}
	if c.podExists(podB) {
		t.Fatalf("clean idle pod %s was not evicted", podB)
	}
	for _, p := range c.evictions() {
		if p == podA {
			t.Fatalf("log says %s was evicted", podA)
		}
	}
}

// A second executor stands for the orchestrator that starts after a crash and knows no run.
func TestLiveStopTaskEndsTheAgentOfACrashedOrchestrator(t *testing.T) {
	c := newCapacityEnv(t, 2, reusing())
	ctx := t.Context()
	ws, err := c.e.Prepare(ctx, taskSpec(t, fmt.Sprintf("it-lost-%d", time.Now().UnixNano()), "task-l"))
	if err != nil {
		t.Fatal(err)
	}
	beat := "while :; do date +%s%N > /workspace/beat; sleep 0.2; done"
	if _, err := c.e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", beat}}); err != nil {
		t.Fatal(err)
	}
	pod := c.e.taskPod("task-l")
	alive := func() bool {
		out, err := exec.Command("kubectl", "--context", c.kctx, "-n", c.ns, "exec", pod, "--", "sh", "-c",
			"a=$(cat /workspace/beat); sleep 1; b=$(cat /workspace/beat); [ \"$a\" = \"$b\" ] && echo no || echo yes").CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return strings.TrimSpace(string(out)) == "yes"
	}
	if !alive() {
		t.Fatal("the agent does not run")
	}
	next := executorIn(t, c, reusing())
	if err := next.StopTask(ctx, "task-l"); err != nil {
		t.Fatal(err)
	}
	if alive() || !c.podExists(pod) {
		t.Fatal("want the agent stopped and its pod kept")
	}
}

func TestLiveBadImageFailsFast(t *testing.T) {
	c := newCapacityEnv(t, 0, kubekit.PodConfig{Image: "does-not-exist.invalid/nope:1"})
	c.e.cfg.Image = "does-not-exist.invalid/nope:1"
	c.e.tmpl, _ = ParseTemplate(nil, c.e.cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	ws, err := c.e.Prepare(ctx, specFor(t, fmt.Sprintf("it-bad-%d", time.Now().UnixNano())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.e.Teardown(context.Background(), ws.RunID) })
	start := time.Now()
	_, err = c.e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "true"})
	took := time.Since(start)
	if err == nil {
		t.Fatal("Start succeeded with an image that does not exist")
	}
	t.Logf("failed after %s: %v", took.Round(time.Second), err)
	if took > 60*time.Second {
		t.Fatalf("took %s, want under 60s", took)
	}
	if !strings.Contains(err.Error(), "ErrImagePull") && !strings.Contains(err.Error(), "ImagePullBackOff") {
		t.Fatalf("error %q names neither ErrImagePull nor ImagePullBackOff", err)
	}
}

func TestLiveRunWaitsForQuotaAndStartsWhenFirstFinishes(t *testing.T) {
	c := newCapacityEnv(t, 1, kubekit.PodConfig{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	prep := func(id string) (runtimekit.Workspace, runtimekit.AgentCmd) {
		ws, err := c.e.Prepare(ctx, specFor(t, fmt.Sprintf("%s-%d", id, time.Now().UnixNano())))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.e.Teardown(context.Background(), ws.RunID) })
		return ws, runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", "sleep 600"}}
	}
	ws1, cmd1 := prep("it-q1")
	if _, err := c.e.Start(ctx, ws1, cmd1); err != nil {
		t.Fatal(err)
	}
	ws2, _ := prep("it-q2")
	cmd2 := runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", "echo second-ran"}}
	done := make(chan error, 1)
	go func() { _, err := c.e.Start(ctx, ws2, cmd2); done <- err }()

	select {
	case err := <-done:
		t.Fatalf("second Start returned while the quota is held: %v", err)
	case <-time.After(10 * time.Second):
	}
	if err := c.e.Stop(ctx, ws1.RunID); err != nil {
		t.Fatal(err)
	}
	released := time.Now()
	if err := c.e.Teardown(ctx, ws1.RunID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second Start: %v", err)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("second Start did not return after the first run was torn down")
	}
	t.Logf("second run started %s after the first was torn down", time.Since(released).Round(time.Second))
	out, err := c.e.Collect(ctx, ws2)
	if err != nil || out.State != core.RunStateSucceeded || !strings.Contains(out.Stdout, "second-ran") {
		t.Fatalf("second run: %+v, %v", out, err)
	}
}
