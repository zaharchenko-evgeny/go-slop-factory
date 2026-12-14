package pod

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// stepClock advances on every reading, so a wait that would take an hour in the cluster is short here.
type stepClock struct {
	mu   sync.Mutex
	t    time.Time
	step time.Duration
}

func (c *stepClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.t
	c.t = c.t.Add(c.step)
	return now
}

func (c *stepClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// startFor prepares an id of task and starts it, so the pod has to be created and awaited.
func startFor(t *testing.T, e *Executor, ctx context.Context, id, task string) (runtimekit.Workspace, error) {
	t.Helper()
	spec := specFor(t, id, core.RepoSpec{Name: "app", URL: "u", Write: true})
	spec.TaskKey = task
	ws, err := e.Prepare(ctx, spec)
	if err != nil {
		t.Fatalf("Prepare %s: %v", id, err)
	}
	_, err = e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"})
	return ws, err
}

func TestStartClassifiesPodState(t *testing.T) {
	cases := []struct {
		name     string
		cfg      kubekit.PodConfig
		quota    int
		statuses []fakeStatus
		want     []string // substrings the start error must carry
	}{
		{
			name:     "quota rejection at create waits for capacity",
			quota:    2,
			statuses: []fakeStatus{{phase: "Pending"}, {ready: true}},
		},
		{
			name:     "pending waits",
			statuses: []fakeStatus{{phase: "Pending"}, {phase: "Pending"}, {phase: "Running", ready: true}},
		},
		{
			name:     "unschedulable waits",
			statuses: []fakeStatus{{phase: "Pending", sched: "Unschedulable"}, {phase: "Running", ready: true}},
		},
		{
			name:     "scheduling gated waits",
			statuses: []fakeStatus{{phase: "Pending", sched: "SchedulingGated"}, {phase: "Running", ready: true}},
		},
		{
			name:     "ErrImagePull fails at once",
			statuses: []fakeStatus{{phase: "Pending", reason: "ErrImagePull", message: "rpc error: not found"}},
			want:     []string{"ErrImagePull", "rpc error: not found"},
		},
		{
			name:     "ImagePullBackOff fails at once",
			statuses: []fakeStatus{{phase: "Pending", reason: "ImagePullBackOff", message: "back-off 5m"}},
			want:     []string{"ImagePullBackOff", "back-off 5m"},
		},
		{
			name:     "InvalidImageName fails at once",
			statuses: []fakeStatus{{phase: "Pending", reason: "InvalidImageName", message: "invalid reference"}},
			want:     []string{"InvalidImageName", "invalid reference"},
		},
		{
			name:     "CreateContainerConfigError fails at once",
			statuses: []fakeStatus{{phase: "Pending", reason: "CreateContainerConfigError", message: "missing secret"}},
			want:     []string{"CreateContainerConfigError", "missing secret"},
		},
		{
			name:     "CrashLoopBackOff fails at once",
			statuses: []fakeStatus{{phase: "Running", reason: "CrashLoopBackOff", message: "back-off restarting"}},
			want:     []string{"CrashLoopBackOff", "back-off restarting"},
		},
		{
			name:     "a pod that never becomes ready fails at queue_timeout",
			cfg:      kubekit.PodConfig{QueueTimeoutSec: 120},
			statuses: []fakeStatus{{phase: "Pending", sched: "Unschedulable"}},
			want:     []string{"not ready within 2m0s", "Unschedulable"},
		},
		{
			name:     "a failed pod fails at once",
			statuses: []fakeStatus{{phase: "Failed"}},
			want:     []string{"pod failed before it was ready"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			k := newFakeKube(t)
			k.quotaLeft = tc.quota
			k.statuses = tc.statuses
			e := newExec(t, tc.cfg, k)
			e.now = (&stepClock{t: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC), step: time.Minute}).now

			ws, err := startFor(t, e, ctx, "r1", "t1")
			if len(tc.want) > 0 {
				if err == nil {
					t.Fatalf("Start = nil, want an error with %q", tc.want)
				}
				for _, want := range tc.want {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("Start error = %q, want %q", err, want)
					}
				}
				if k.pod("factory-fx-r1") != nil {
					t.Fatal("a pod that cannot become ready must be deleted")
				}
				return
			}
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			if k.pod("factory-fx-r1") == nil {
				t.Fatal("Start must keep the ready pod")
			}
			if want := tc.quota + 1; k.countCalls("create -f -") < want {
				t.Fatalf("creates = %d, want the %d rejected attempts retried", k.countCalls("create -f -"), tc.quota)
			}
			if err := e.Teardown(ctx, ws.RunID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStartEvictsIdlePodsWhileWaiting(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	e := newExec(t, kubekit.PodConfig{Config: common.Config{Checkout: "container", Reuse: true, ReuseTTL: "1h"}}, k)
	clock := &stepClock{t: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC), step: time.Minute}
	e.now = clock.now
	var logs []string
	e.logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }

	ws, err := startFor(t, e, ctx, "r1", "t1") // leaves factory-fx-task-t1 idle
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Collect(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if err := e.Teardown(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
	idle := e.taskPod("t1")
	if k.pod(idle) == nil {
		t.Fatal("the first run must leave an idle task pod")
	}

	clock.advance(time.Hour)
	k.statuses = []fakeStatus{{phase: "Pending"}, {phase: "Pending"}, {phase: "Running", ready: true}}
	ws2, err := startFor(t, e, ctx, "r2", "t2")
	if err != nil {
		t.Fatalf("Start while a quota never frees: %v", err)
	}
	if k.pod(idle) != nil {
		t.Fatalf("idle pod %s was not evicted", idle)
	}
	if k.pod(e.taskPod("t2")) == nil {
		t.Fatal("the waiting pod must survive its own eviction pass")
	}
	if len(logs) != 1 || !strings.Contains(logs[0], idle) {
		t.Fatalf("logs = %v, want one line naming %s", logs, idle)
	}
	if err := e.Teardown(ctx, ws2.RunID); err != nil {
		t.Fatal(err)
	}
}

func TestEvictIdleKeepsPodsWithUnpushedCommits(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	e := newExec(t, kubekit.PodConfig{Config: common.Config{Checkout: "container", Reuse: true}}, k)
	k.shellOut = func(_, script string) (string, error) {
		if strings.Contains(script, "rev-list") {
			return "2\n", nil
		}
		return "0", nil
	}
	ws, err := startFor(t, e, ctx, "r1", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Collect(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if err := e.Teardown(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
	evicted, err := e.EvictIdle(ctx)
	if err != nil || len(evicted) != 0 {
		t.Fatalf("EvictIdle = %v, %v; want nothing evicted", evicted, err)
	}
	if k.pod(e.taskPod("t1")) == nil {
		t.Fatal("EvictIdle deleted a pod whose workspace holds unpushed commits")
	}
}

func TestEvictIdleKeepsPodsItCannotInspect(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	e := newExec(t, kubekit.PodConfig{Config: common.Config{Checkout: "container", Reuse: true}}, k)
	k.shellOut = func(_, script string) (string, error) {
		if strings.Contains(script, "rev-list") {
			return "", errors.New("exit status 128: detected dubious ownership")
		}
		return "0", nil
	}
	ws, err := startFor(t, e, ctx, "r1", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Collect(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if err := e.Teardown(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
	evicted, err := e.EvictIdle(ctx)
	if err == nil || len(evicted) != 0 {
		t.Fatalf("EvictIdle = %v, %v; want nothing evicted and the inspection error", evicted, err)
	}
	if k.pod(e.taskPod("t1")) == nil {
		t.Fatal("EvictIdle deleted a pod whose workspace it could not inspect")
	}
}
func TestQueueWaitDoesNotConsumeTheAgentTimeout(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	k.statuses = []fakeStatus{{phase: "Pending"}, {phase: "Pending"}, {phase: "Pending"}, {ready: true}}
	// timeout: bounds the agent run, not the wait for capacity: Start only waits, Collect runs the agent
	e := newExec(t, kubekit.PodConfig{Config: common.Config{TimeoutSec: 1}}, k)
	e.retryDelay = 300 * time.Millisecond
	ws, err := startFor(t, e, ctx, "r1", "t1")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if out, err := e.Collect(ctx, ws); err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect = %+v, %v; the wait must not consume the agent timeout", out, err)
	}
	if err := e.Teardown(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
}
