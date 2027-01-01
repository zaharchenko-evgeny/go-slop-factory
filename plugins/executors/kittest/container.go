package kittest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// ContainerRuntime is an executor that checks out repositories inside its container, pod or
// sandbox and keeps one of them per task.
type ContainerRuntime interface {
	runtimekit.Executor
	runtimekit.ContainerExecutor
}

// ContainerHarness supplies a reusing, container-checkout executor over a fake backend.
// A "target" is the container, pod or sandbox that backs one task.
type ContainerHarness struct {
	Executor ContainerRuntime
	// RunCmd finishes at once with exit code 0; LongCmd runs until ReleaseLong.
	RunCmd  func() runtimekit.AgentCmd
	LongCmd func() runtimekit.AgentCmd
	// ReleaseLong lets the long run in the task's target exit.
	ReleaseLong func(taskKey string)
	// SetShell answers every script the executor runs in a target; target is TaskTarget's name.
	SetShell   func(fn func(target, script string) (stdout string, err error))
	TaskTarget func(taskKey string) string
	// Exists reports whether the task's target exists, running or not.
	Exists func(taskKey string) bool
	// Creates counts the targets created so far.
	Creates func() int
	// Age moves time forward for both the executor and the backend's idle timestamps.
	Age func(d time.Duration)
	// Evictable reports whether the executor can inspect an idle target's workspace, and so can
	// evict one. Executors whose idle targets are stopped and unreadable leave it false.
	Evictable bool
	// Image is the image or template the executor names in a preflight failure.
	Image string
}

// ContainerSpec is a container-checkout spec for one run of a task with a writable repository.
func ContainerSpec(t *testing.T, factory string, id core.RunID, taskKey string) runtimekit.WorkspaceSpec {
	t.Helper()
	state := t.TempDir()
	run := filepath.Join(state, "runs", string(id))
	for _, d := range []string{"skills", "config"} {
		if err := os.MkdirAll(filepath.Join(run, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return runtimekit.WorkspaceSpec{
		FactoryName: factory, RunID: id, TaskKey: taskKey, Branch: "factory/" + taskKey, StateDir: state,
		EnvironmentName: "main",
		Environment:     core.EnvironmentSpec{Repos: []core.RepoSpec{{Name: "app", URL: "https://example.com/app.git", Branch: "main", Write: true}}},
		SkillsDir:       filepath.Join(run, "skills"), ConfigDir: filepath.Join(run, "config"),
		DefinitionDir: t.TempDir(), AgentName: "dev",
	}
}

// RunContainer runs the runtimekit.ContainerExecutor conformance suite. newHarness builds an
// executor whose reuse_ttl is reuseTTL ("" for none).
func RunContainer(t *testing.T, newHarness func(t *testing.T, reuseTTL string) ContainerHarness) {
	cs := containerSuite{ctx: context.Background(), new: newHarness}
	t.Run("container checkout and task reuse are reported", cs.reportsCapabilities)
	t.Run("git operations run in the task target and surface failures", cs.gitOperations)
	t.Run("one target per task, reused across runs and stops until released", cs.taskReuse)
	t.Run("a run cannot start twice until it is collected", cs.doubleStart)
	t.Run("PruneIdle removes idle task targets past reuse_ttl except kept and active ones", cs.pruneIdle)
	t.Run("PruneIdle does nothing without reuse_ttl", cs.pruneWithoutTTL)
	t.Run("EvictIdle removes idle task targets oldest first, sparing active ones and unpushed work", cs.evictIdle)
	t.Run("EvictIdle keeps a target it cannot inspect", cs.evictIdleFailsClosed)
	t.Run("preflight installs the run's tools before the agent", cs.preflightInstallsTools)
	t.Run("preflight fails when the agent binary is missing", cs.preflightMissingBinary)
	t.Run("preflight reports a missing tool when the run has no network", cs.preflightNoNetwork)
	t.Run("preflight is a no-op when the target already holds the tools", cs.preflightToolsPresent)
	t.Run("the environment setup script runs after the checkout", cs.environmentSetupScript)
}

type containerSuite struct {
	ctx context.Context
	new func(t *testing.T, reuseTTL string) ContainerHarness
}

func (cs containerSuite) prepare(t *testing.T, h ContainerHarness, id core.RunID, task string) runtimekit.Workspace {
	t.Helper()
	ws, err := h.Executor.Prepare(cs.ctx, ContainerSpec(t, h.Executor.Name(), id, task))
	if err != nil {
		t.Fatalf("Prepare %s: %v", id, err)
	}
	return ws
}

func (cs containerSuite) collect(t *testing.T, h ContainerHarness, ws runtimekit.Workspace) {
	t.Helper()
	if out, err := h.Executor.Collect(cs.ctx, ws); err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect %s = %+v, %v", ws.RunID, out, err)
	}
}

// runOnce prepares, runs to completion and tears down one run of a task.
func (cs containerSuite) runOnce(t *testing.T, h ContainerHarness, id core.RunID, task string) {
	t.Helper()
	ws := cs.prepare(t, h, id, task)
	if _, err := h.Executor.Start(cs.ctx, ws, h.RunCmd()); err != nil {
		t.Fatalf("Start %s: %v", id, err)
	}
	cs.collect(t, h, ws)
	if err := h.Executor.Teardown(cs.ctx, id); err != nil {
		t.Fatalf("Teardown %s: %v", id, err)
	}
}

func (cs containerSuite) reportsCapabilities(t *testing.T) {
	h := cs.new(t, "")
	if !h.Executor.ContainerCheckout() || !h.Executor.ReusesTask() {
		t.Fatalf("ContainerCheckout=%v ReusesTask=%v, want both true", h.Executor.ContainerCheckout(), h.Executor.ReusesTask())
	}
}

// shellLog answers every script with a settable result and records where each ran.
type shellLog struct {
	mu      sync.Mutex
	targets []string
	scripts int
	stdout  string
	fail    error
}

func (l *shellLog) run(target, _ string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.targets = append(l.targets, target)
	l.scripts++
	return l.stdout, l.fail
}

func (l *shellLog) set(stdout string, fail error) {
	l.mu.Lock()
	l.stdout, l.fail = stdout, fail
	l.mu.Unlock()
}

func (l *shellLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.scripts
}

func (cs containerSuite) gitOperations(t *testing.T) {
	ctx, h, log := cs.ctx, cs.new(t, ""), &shellLog{}
	h.SetShell(log.run)
	ws := cs.prepare(t, h, "r1", "t1")
	if _, err := h.Executor.Start(ctx, ws, h.RunCmd()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Executor.Teardown(context.Background(), "r1") }()

	log.set("  abc123\n", nil)
	if sha, err := h.Executor.HeadSHA(ctx, ws); err != nil || sha != "abc123" {
		t.Fatalf("HeadSHA = %q, %v", sha, err)
	}
	before := log.count()
	if sha, err := h.Executor.HeadSHA(ctx, runtimekit.Workspace{RunID: "r1"}); err != nil || sha != "" || log.count() != before {
		t.Fatalf("HeadSHA without a work dir = %q, %v (ran %d scripts), want empty and no script", sha, err, log.count()-before)
	}
	for out, want := range map[string]bool{"0\n": false, "2\n": true} {
		log.set(out, nil)
		if un, err := h.Executor.HasUnpushedCommits(ctx, ws); err != nil || un != want {
			t.Fatalf("HasUnpushedCommits(%q) = %v, %v, want %v", out, un, err, want)
		}
		if ahead, err := h.Executor.AheadOfBase(ctx, ws, core.RepoSpec{Name: "app", Branch: "main"}); err != nil || ahead != want {
			t.Fatalf("AheadOfBase(%q) = %v, %v, want %v", out, ahead, err, want)
		}
	}
	log.set("", nil)
	if err := h.Executor.VerifyHygiene(ctx, ws); err != nil {
		t.Fatalf("VerifyHygiene: %v", err)
	}
	log.set("remote noise\ndeadbeef\n", nil)
	if sha, err := h.Executor.PushBranch(ctx, ws, "ez/b"); err != nil || sha != "deadbeef" {
		t.Fatalf("PushBranch = %q, %v", sha, err)
	}
	before = log.count()
	if _, err := h.Executor.PushBranch(ctx, ws, ""); err == nil || log.count() != before {
		t.Fatalf("PushBranch with empty branch: err=%v, ran %d scripts; want an error and no script", err, log.count()-before)
	}
	cs.gitFailures(t, h, log, ws)
	log.mu.Lock()
	defer log.mu.Unlock()
	for _, target := range log.targets {
		if target != h.TaskTarget("t1") {
			t.Fatalf("script ran in %q, want the task target %q", target, h.TaskTarget("t1"))
		}
	}
}

func (cs containerSuite) gitFailures(t *testing.T, h ContainerHarness, log *shellLog, ws runtimekit.Workspace) {
	ctx, boom := cs.ctx, errors.New("boom")
	log.set("", boom)
	if _, err := h.Executor.HeadSHA(ctx, ws); !errors.Is(err, boom) {
		t.Fatalf("HeadSHA error = %v, want boom", err)
	}
	_, unpushed := h.Executor.HasUnpushedCommits(ctx, ws)
	_, push := h.Executor.PushBranch(ctx, ws, "ez/b")
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"HasUnpushedCommits": {unpushed, "unpushed"},
		"VerifyHygiene":      {h.Executor.VerifyHygiene(ctx, ws), "hygiene"},
		"PushBranch":         {push, "push ez/b"},
	} {
		if !errors.Is(tc.err, boom) || !strings.Contains(tc.err.Error(), tc.want) {
			t.Fatalf("%s error = %v, want it to wrap boom and mention %q", name, tc.err, tc.want)
		}
	}
}

func (cs containerSuite) taskReuse(t *testing.T) {
	ctx, h := cs.ctx, cs.new(t, "")
	cs.runOnce(t, h, "r1", "t1")
	if h.Creates() != 1 || !h.Exists("t1") {
		t.Fatalf("after r1: creates=%d exists=%v, want 1 and true", h.Creates(), h.Exists("t1"))
	}
	cs.runOnce(t, h, "r2", "t1")
	if h.Creates() != 1 {
		t.Fatalf("second run of the same task created a target: creates=%d", h.Creates())
	}
	cs.runOnce(t, h, "r3", "t2")
	if h.Creates() != 2 {
		t.Fatalf("another task must get its own target: creates=%d", h.Creates())
	}
	if err := h.Executor.StopTask(ctx, "t1"); err != nil || !h.Exists("t1") {
		t.Fatalf("StopTask: err=%v exists=%v, want the target kept", err, h.Exists("t1"))
	}
	cs.runOnce(t, h, "r4", "t1")
	if h.Creates() != 2 {
		t.Fatalf("a stopped target must be reused, not recreated: creates=%d", h.Creates())
	}
	for _, key := range []string{"", "missing"} {
		if err := h.Executor.StopTask(ctx, key); err != nil {
			t.Fatalf("StopTask(%q): %v", key, err)
		}
		if err := h.Executor.ReleaseTask(ctx, key); err != nil {
			t.Fatalf("ReleaseTask(%q): %v", key, err)
		}
	}
	if err := h.Executor.ReleaseTask(ctx, "t1"); err != nil || h.Exists("t1") || !h.Exists("t2") {
		t.Fatalf("ReleaseTask(t1): err=%v t1=%v t2=%v, want t1 gone and t2 kept", err, h.Exists("t1"), h.Exists("t2"))
	}
	if err := h.Executor.ReleaseTask(ctx, "t1"); err != nil {
		t.Fatalf("repeat ReleaseTask: %v", err)
	}
	cs.runOnce(t, h, "r5", "t1")
	if h.Creates() != 3 {
		t.Fatalf("a released task must get a new target: creates=%d", h.Creates())
	}
}

func (cs containerSuite) doubleStart(t *testing.T) {
	ctx, h := cs.ctx, cs.new(t, "")
	ws := cs.prepare(t, h, "r1", "t1")
	if _, err := h.Executor.Start(ctx, ws, h.LongCmd()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Executor.Teardown(context.Background(), "r1") }()
	if _, err := h.Executor.Start(ctx, ws, h.LongCmd()); err == nil {
		t.Fatal("second Start of a running run must fail")
	}
	h.ReleaseLong("t1")
	cs.collect(t, h, ws)
	if _, err := h.Executor.Start(ctx, ws, h.RunCmd()); err != nil {
		t.Fatalf("Start after Collect: %v", err)
	}
	cs.collect(t, h, ws)
}

func (cs containerSuite) pruneIdle(t *testing.T) {
	ctx, h := cs.ctx, cs.new(t, "1h")
	prune := func(want int, keep ...string) {
		t.Helper()
		if n, err := h.Executor.PruneIdle(ctx, keep); err != nil || n != want {
			t.Fatalf("PruneIdle(keep=%v) = %d, %v; want %d", keep, n, err, want)
		}
	}
	idle := func(id core.RunID, task string) {
		t.Helper()
		cs.runOnce(t, h, id, task)
		if err := h.Executor.StopTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	idle("r1", "t1")
	idle("r2", "t2")
	prune(0) // not idle long enough
	h.Age(2 * time.Hour)
	idle("r3", "t3") // idle only just now
	prune(1, "t1")   // t2 is old, t1 is kept, t3 is fresh
	if h.Exists("t2") || !h.Exists("t1") || !h.Exists("t3") {
		t.Fatalf("after first prune: t1=%v t2=%v t3=%v, want true false true", h.Exists("t1"), h.Exists("t2"), h.Exists("t3"))
	}
	prune(1) // t1 is no longer kept
	if h.Exists("t1") || !h.Exists("t3") {
		t.Fatalf("after second prune: t1=%v t3=%v, want false true", h.Exists("t1"), h.Exists("t3"))
	}
	cs.pruneSparesActiveRuns(t, h, prune)
}

// pruneSparesActiveRuns checks that a run in this process protects its target even when the
// backend calls the target idle, and that the target is prunable once the run ends.
func (cs containerSuite) pruneSparesActiveRuns(t *testing.T, h ContainerHarness, prune func(want int, keep ...string)) {
	ctx := cs.ctx
	ws := cs.prepare(t, h, "r4", "t3")
	if _, err := h.Executor.Start(ctx, ws, h.LongCmd()); err != nil {
		t.Fatal(err)
	}
	if err := h.Executor.StopTask(ctx, "t3"); err != nil {
		t.Fatal(err)
	}
	h.Age(2 * time.Hour)
	prune(0)
	if !h.Exists("t3") {
		t.Fatal("PruneIdle removed a target with an active run")
	}
	h.ReleaseLong("t3")
	cs.collect(t, h, ws)
	if err := h.Executor.Teardown(ctx, "r4"); err != nil {
		t.Fatal(err)
	}
	if err := h.Executor.StopTask(ctx, "t3"); err != nil {
		t.Fatal(err)
	}
	h.Age(2 * time.Hour)
	prune(1)
	if h.Exists("t3") {
		t.Fatal("PruneIdle kept an idle target after its run ended")
	}
}

func (cs containerSuite) pruneWithoutTTL(t *testing.T) {
	ctx, h := cs.ctx, cs.new(t, "")
	cs.runOnce(t, h, "r1", "t1")
	if err := h.Executor.StopTask(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	h.Age(1000 * time.Hour)
	if n, err := h.Executor.PruneIdle(ctx, nil); err != nil || n != 0 || !h.Exists("t1") {
		t.Fatalf("PruneIdle = %d, %v exists=%v, want 0, nil, true", n, err, h.Exists("t1"))
	}
}

// evictIdle checks the order EvictIdle frees capacity in and the two guards around it. An
// executor that cannot inspect an idle target evicts nothing, which is the other half of the
// contract: it must never delete work it could not read.
func (cs containerSuite) evictIdle(t *testing.T) {
	ctx, h := cs.ctx, cs.new(t, "")
	unpushed := map[string]string{}
	h.SetShell(func(target, _ string) (string, error) {
		if n := unpushed[target]; n != "" {
			return n, nil
		}
		return "0", nil
	})
	evict := func(want ...string) {
		t.Helper()
		got, err := h.Executor.EvictIdle(ctx)
		if err != nil {
			t.Fatalf("EvictIdle: %v", err)
		}
		if len(got) != len(want) {
			t.Fatalf("EvictIdle = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("EvictIdle = %v, want %v", got, want)
			}
		}
	}
	idle := func(id core.RunID, task string) {
		t.Helper()
		cs.runOnce(t, h, id, task)
		if err := h.Executor.StopTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	idle("r1", "t1") // the oldest
	h.Age(time.Hour)
	idle("r2", "t2")
	ws := cs.prepare(t, h, "r3", "t3") // an active run protects its target
	if _, err := h.Executor.Start(ctx, ws, h.LongCmd()); err != nil {
		t.Fatal(err)
	}
	if !h.Evictable {
		evict()
		for _, task := range []string{"t1", "t2", "t3"} {
			if !h.Exists(task) {
				t.Fatalf("EvictIdle deleted %s without inspecting its workspace", task)
			}
		}
		return
	}
	evict(h.TaskTarget("t1"), h.TaskTarget("t2"))
	if h.Exists("t1") || h.Exists("t2") || !h.Exists("t3") {
		t.Fatalf("after the first eviction: t1=%v t2=%v t3=%v, want false false true", h.Exists("t1"), h.Exists("t2"), h.Exists("t3"))
	}
	h.ReleaseLong("t3")
	cs.collect(t, h, ws)
	if err := h.Executor.Teardown(ctx, "r3"); err != nil {
		t.Fatal(err)
	}
	if err := h.Executor.StopTask(ctx, "t3"); err != nil {
		t.Fatal(err)
	}
	unpushed[h.TaskTarget("t3")] = "2\n"
	evict()
	if !h.Exists("t3") {
		t.Fatal("EvictIdle deleted a target whose workspace holds unpushed commits")
	}
	delete(unpushed, h.TaskTarget("t3"))
	evict(h.TaskTarget("t3"))
	if h.Exists("t3") {
		t.Fatal("EvictIdle kept a clean idle target")
	}
}

// evictIdleFailsClosed checks that an inspector failure is not an empty workspace: the target
// stays, and the error is reported so the caller does not read it as capacity made.
func (cs containerSuite) evictIdleFailsClosed(t *testing.T) {
	ctx, h := cs.ctx, cs.new(t, "")
	if !h.Evictable {
		t.Skip("executor cannot inspect an idle target")
	}
	cs.runOnce(t, h, "r1", "t1")
	if err := h.Executor.StopTask(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	h.SetShell(func(string, string) (string, error) { return "", errors.New("exit status 128") })
	got, err := h.Executor.EvictIdle(ctx)
	if err == nil || len(got) != 0 || !h.Exists("t1") {
		t.Fatalf("EvictIdle on an uninspectable target = %v, %v, exists=%v; want nothing evicted and an error", got, err, h.Exists("t1"))
	}
}
