package pod

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// liveExecutor builds an executor against the cluster named by FACTORY_K8S_CONTEXT and skips
// the test when it is unset. Set FACTORY_K8S_IMAGE to change the agent image (needs sh, tar,
// wc, tail, head and git).
func liveExecutor(t *testing.T, wrap func(kubekit.Runner) kubekit.Runner) (*Executor, string) {
	t.Helper()
	return liveExecutorWith(t, wrap, Config{})
}

func liveExecutorWith(t *testing.T, wrap func(kubekit.Runner) kubekit.Runner, cfg Config) (*Executor, string) {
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
	cmd := runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", script}, Env: map[string]string{"FACTORY_OUT": ws.OutDir}, Stdout: &seen}
	return ws, cmd, &seen
}

const writeOutcome = `echo '{"node":"dev","outcome":"done","note":"from pod"}' > "$FACTORY_OUT/outcome.json"`

func TestLiveRunCollectsOutcomeAndTearsDown(t *testing.T) {
	e, kctx := liveExecutor(t, nil)
	id := fmt.Sprintf("it-ok-%d", time.Now().UnixNano())
	ws, cmd, seen := liveRun(t, e, id, "git --version; echo hello-from-pod; "+writeOutcome)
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
	if out.State != core.RunStateSucceeded || out.Outcome == nil || out.Outcome.Outcome != "done" || out.Outcome.Note != "from pod" {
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
	ws, cmd, seen := liveRun(t, e, id, "echo one; sleep 5; echo two; sleep 3; echo three; "+writeOutcome)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if _, err := e.Start(ctx, ws, cmd); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != core.RunStateSucceeded || out.Outcome == nil {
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
			e, kctx := liveExecutorWith(t, nil, Config{NetworkEnforced: true})
			id := fmt.Sprintf("it-net-%s-%d", tc.mode, time.Now().UnixNano())
			sp := specFor(t, id)
			sp.Environment.Network = core.NetworkPolicy{Mode: tc.mode}
			ws, err := e.Prepare(context.Background(), sp)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = e.Teardown(context.Background(), ws.RunID) })
			cmd := runtimekit.AgentCmd{Binary: "sh", Args: []string{"-c", probe + writeOutcome}, Env: map[string]string{"FACTORY_OUT": ws.OutDir}}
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
