package local_test

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/factorycmd"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/agents"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/localgit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/markdown"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	agentkittest "github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/sqlite"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/surfaces/local"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	triggerwebhook "github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggers/webhook"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const (
	devScript = `set -e
cp ../ro-repo/README.md from-ro.txt
echo 'package main' > main.go
git add main.go from-ro.txt
git commit -q -m 'feat: add main'
factory outcome done --note 'added main.go'`

	// The reviewer only approves when its checkout is the pushed branch.
	reviewScript = `set -e
git log -1 --format=%s | grep -q 'feat: add main'
test -f main.go
factory outcome approve --note 'lgtm'`
)

// git, bareRepo and writeYAML are the shared checkout helpers of the runtimekit kittest fixture.
var (
	git       = agentkittest.Git
	bareRepo  = agentkittest.BareRepo
	writeYAML = agentkittest.WriteYAML
)

func newRegistry() (*core.Registry, error) {
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{trackerkit.Plugin(), triggerkit.Plugin(), triggerwebhook.Plugin(), vcs.Plugin(), runtimekit.Plugin(), markdown.Plugin(), localgit.Plugin(), agents.Plugin(), executors.Plugin(), sqlite.Plugin(), observerkit.Plugin(), local.Plugin()} {
		if err := reg.Register(p); err != nil {
			return nil, err
		}
	}
	runtimekit.RegisterExecutor(reg, "delayed-start", delayedStartFactory)
	return reg, nil
}

// helperDaemonEnv makes the test binary act as the factory CLI that a background Start spawns:
// "run" serves `-C <dir> --surface <name> start --foreground`, "fail" exits at once.
const helperDaemonEnv = "LOCAL_SURFACE_HELPER_DAEMON"

func TestMain(m *testing.M) {
	// The worktree executor puts the running binary first on the agent's PATH as `factory`, so an
	// agent script's `factory outcome` runs the real CLI here.
	if filepath.Base(os.Args[0]) == "factory" {
		factorycmd.Main()
	}
	if mode := os.Getenv(helperDaemonEnv); mode != "" {
		os.Exit(helperDaemon(mode, os.Args[1:]))
	}
	os.Exit(m.Run())
}

func helperDaemon(mode string, args []string) int {
	if len(args) != 6 || args[0] != "-C" || args[2] != "--surface" || args[4] != "start" || args[5] != "--foreground" {
		fmt.Fprintf(os.Stderr, "unexpected daemon args %q\n", args)
		return 2
	}
	if mode == "fail" {
		fmt.Fprintln(os.Stderr, "boom: helper daemon refused to start")
		return 3
	}
	reg, err := newRegistry()
	if err == nil {
		var def core.Definition
		if def, err = core.LoadDefinition(args[1]); err == nil {
			var surf core.Surface
			if surf, err = reg.NewSurface(args[3], def.Factory.Surfaces[args[3]]); err == nil {
				err = surf.Start(context.Background(), def, core.StartOpts{Foreground: true})
			}
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

type fixture struct {
	t        *testing.T
	root     string
	def      core.Definition
	reg      *core.Registry
	surf     core.Surface
	tasksDir string
	vcsDir   string
	loaded   bool // def is what the files of the definition load to, so sync leaves them
}

type effects = []map[string]any

// setRuntime applies mutate to the agent runtime sections of the fixture's definition.
func (f *fixture) setRuntime(mutate func(*runtimekit.Declared)) {
	rk := runtimekit.Config(f.def)
	mutate(&rk)
	f.def.Factory = runtimekit.Set(f.def.Factory, rk)
}

// sync writes f.def to its directory, so the `factory outcome` an agent runs reads the definition
// the test drives.
func (f *fixture) sync() core.Definition {
	f.t.Helper()
	if f.loaded {
		return f.def
	}
	writeYAML(f.t, filepath.Join(f.def.Dir, "factory.yaml"), f.def.Factory)
	writeYAML(f.t, filepath.Join(f.def.Dir, "workflow.yaml"), f.def.Workflow)
	return f.def
}

func (f *fixture) setAgent(name string, spec runtimekit.AgentSpec) {
	f.setRuntime(func(d *runtimekit.Declared) { d.Agents[name] = spec })
}

func (f *fixture) setExecutor(name string, cfg runtimekit.ExecutorConfig) {
	f.setRuntime(func(d *runtimekit.Declared) { d.Executors[name] = cfg })
}

func newFixture(t *testing.T, dev string) *fixture {
	t.Helper()
	root := t.TempDir()
	t.Setenv("FACTORY_STATE", filepath.Join(root, "state"))
	f := &fixture{t: t, root: root, tasksDir: filepath.Join(root, "tasks"), vcsDir: filepath.Join(root, "vcs")}
	if err := os.MkdirAll(f.vcsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	app, ro := bareRepo(t, f.vcsDir, "app"), bareRepo(t, f.vcsDir, "ro-repo")
	f.writeTask("T-1", "Add main", "in-dev")

	defDir := filepath.Join(root, "def")
	for role, body := range map[string]string{"dev": "You are the developer.\n", "reviewer": "You are the reviewer.\n"} {
		p := filepath.Join(defDir, "roles", role, "role.md")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeYAML(t, filepath.Join(defDir, "factory.yaml"), runtimekit.Set(core.FactoryConfig{Name: "testfactory", Trackers: map[string]core.ProviderConfig{"tasks": {Adapter: "markdown", Config: map[string]any{"path": f.tasksDir}}}, Config: map[string]any{"vcs": map[string]core.ProviderConfig{"git": {Adapter: "local-git", Config: map[string]any{"base_dir": f.vcsDir}}}}, Environments: map[string]core.EnvironmentSpec{"main": {
		Tracker: "tasks", VCS: "git",
		Repos: []core.RepoSpec{
			{Name: "app", URL: app, Branch: "main", Write: true},
			{Name: "ro-repo", URL: ro, Branch: "main"},
		},
	}}, Surfaces: map[string]core.SurfaceConfig{"local": {Type: "local", Config: map[string]any{"executor": "host", "poll_interval": "50ms", "max_parallel": 2}}}}, runtimekit.Declared{Defaults: runtimekit.DefaultsConfig{Harness: "shell", Settings: map[string]any{"branch_pattern": "factory/{ticket}-{slug}"}}, Roles: map[string]runtimekit.RoleSpec{"dev": {Prompt: "roles/dev/role.md"}, "reviewer": {Prompt: "roles/reviewer/role.md"}}, Agents: map[string]runtimekit.AgentSpec{
		"dev":      {Role: "dev", Harness: "shell", Settings: map[string]any{"command": dev}},
		"reviewer": {Role: "reviewer", Harness: "shell", Settings: map[string]any{"command": reviewScript}},
	}, Executors: map[string]runtimekit.ExecutorConfig{"host": {Type: "worktree"}}}))
	writeYAML(t, filepath.Join(defDir, "workflow.yaml"), core.WorkflowConfig{
		Stages: core.StagesConfig{
			Final:   []string{"done"},
			Waiting: map[string]core.WaitingStageSpec{"in-review": {Wait: "false"}},
			Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "dev", Timeout: "1h"}},
		},
		Rules: []core.RawRule{{
			ID: "merge-ready", On: []string{core.EventStageChanged, core.EventScheduleTick},
			When: "task.stage == 'in-review' && pr != null && pr.approved_at_head && !pr.merged && !pr.conflicting",
			Do:   effects{{"merge": map[string]any{"expect": map[string]any{"head": "$pr.head"}}}, {"stage.set": "done"}},
		}},
		Nodes: map[string]core.NodeSpec{
			"dev": {Agent: "dev", On: []string{core.EventStageChanged}, When: "task.stage == 'in-dev'", Config: map[string]any{"output": "create-pr"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "in-review"}}}}},
			"review": {Agent: "reviewer", On: []string{core.EventStageChanged}, Config: map[string]any{"output": "read-only"},
				When: "task.stage == 'in-review' && pr != null && !pr.approved_at_head && !pr.changes_requested_at_head",
				Outcomes: map[string]core.OutcomeSpec{"approve": {Do: effects{
					{"review.put": map[string]any{"verdict": "approve", "expect": map[string]any{"head": "$pr.head"}}}}}}},
		},
	})

	reg, err := newRegistry()
	if err != nil {
		t.Fatal(err)
	}
	def, err := core.LoadDefinition(defDir)
	if err != nil {
		t.Fatal(err)
	}
	surf, err := reg.NewSurface("local", def.Factory.Surfaces["local"])
	if err != nil {
		t.Fatal(err)
	}
	f.def, f.reg, f.surf = def, reg, surf
	return f
}

func (f *fixture) writeTask(id, title, stage string) {
	f.t.Helper()
	body := "---\nid: " + id + "\ntitle: " + title + "\nstage: " + stage + "\n---\n\nDo the thing.\n"
	if err := os.MkdirAll(f.tasksDir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.tasksDir, id+".md"), []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) ref() core.TaskRef { return core.TaskRef{Tracker: "tasks", ID: "T-1"} }

func (f *fixture) task() core.TaskFacts {
	f.t.Helper()
	tr, err := f.reg.NewTracker("tasks", f.def.Factory.Trackers["tasks"])
	if err != nil {
		f.t.Fatal(err)
	}
	tf, err := tr.ReadTask(context.Background(), f.ref())
	if err != nil {
		f.t.Fatal(err)
	}
	return tf
}

func (f *fixture) pr() *vcs.PRFacts {
	f.t.Helper()
	v, err := vcs.NewAdapter(f.reg, "git", vcsProvider(f, "git"))
	if err != nil {
		f.t.Fatal(err)
	}
	pr, err := v.ReadPR(context.Background(), f.def.Factory.Environments["main"].Repos[0], "factory/t-1-add-main")
	if err != nil {
		f.t.Fatal(err)
	}
	return pr
}

func (f *fixture) runs() []runtimekit.RunRecord {
	f.t.Helper()
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		f.t.Fatal(err)
	}
	j := openSqlite(f.t, f.reg, sd.File(statekit.DefaultJournalFile))
	defer j.Close()
	runs, err := j.ListRuns(context.Background(), 50)
	if err != nil {
		f.t.Fatal(err)
	}
	return runs
}

func (f *fixture) appGit(args ...string) string {
	f.t.Helper()
	return git(f.t, filepath.Join(f.vcsDir, "app.git"), args...)
}

func (f *fixture) worktreeLeftovers() []string {
	sd, _ := statekit.NewStateDir(f.def.Factory.Name)
	entries, _ := os.ReadDir(filepath.Join(sd.WorktreeRoot(""), f.def.Factory.Name))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestFullFlowDevReviewMerge(t *testing.T) {
	script := devScript + "\n" + `printf '%s\n' '{"type":"result","usage":{"input_tokens":42},"cost_usd":1.25}'`
	f := newFixture(t, script)
	ctx := context.Background()

	res, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if res == nil {
		t.Fatal("nil TickResult")
	}
	task := f.task()
	if task.Stage != "done" || !task.Closed {
		t.Fatalf("task = stage %q closed %v", task.Stage, task.Closed)
	}
	var stages []string
	for _, h := range trackerkit.History(task) {
		stages = append(stages, h.Stage)
	}
	if strings.Join(stages, ",") != "in-review,done" {
		t.Fatalf("stage history = %v", stages)
	}
	pr := f.pr()
	if pr == nil || !pr.Merged || pr.Number != 1 {
		t.Fatalf("pr = %+v", pr)
	}
	if got := f.appGit("show", "main:main.go"); got != "package main" {
		t.Fatalf("main.go on base = %q", got)
	}
	if got := f.appGit("show", "main:from-ro.txt"); got != "ro-repo readme" {
		t.Fatalf("agent must have read the read-only sibling, got %q", got)
	}
	if got := f.appGit("log", "main", "--format=%s"); !strings.Contains(got, "feat: add main") || !strings.Contains(got, "Merge pull request #1") {
		t.Fatalf("base log:\n%s", got)
	}
	runs := f.runs()
	if len(runs) != 2 {
		t.Fatalf("runs = %+v", runs)
	}
	nodes := map[string]runtimekit.RunRecord{}
	for _, r := range runs {
		nodes[r.Node] = r
		if r.State != core.RunStateSucceeded || r.TaskID != "T-1" || r.Environment != "main" || r.Executor != "host" || r.FinishedAt.IsZero() {
			t.Errorf("run %+v", r)
		}
	}
	if usage := nodes["dev"].Usage; usage.InputTokens != 42 || usage.CostUSD != 1.25 {
		t.Fatalf("journaled dev usage = %+v", usage)
	}
	if nodes["dev"].State != core.RunStateSucceeded || nodes["review"].State != core.RunStateSucceeded {
		t.Fatalf("runs: %+v", nodes)
	}
	if left := f.worktreeLeftovers(); len(left) != 0 {
		t.Fatalf("worktrees not torn down: %v", left)
	}
	st, err := f.surf.Status(ctx, f.def)
	if err != nil || !st.Deployed || st.Running || st.ActiveRuns != 0 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	// A finished task is a no-op to drive again.
	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if len(f.runs()) != 2 {
		t.Fatal("re-driving a final task must not start runs")
	}
}

func TestStepStopsAfterOneIteration(t *testing.T) {
	f := newFixture(t, devScript)
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	if task := f.task(); task.Stage != "in-review" {
		t.Fatalf("stage = %q", task.Stage)
	}
	pr := f.pr()
	if pr == nil || pr.Merged || pr.ApprovedAtHead {
		t.Fatalf("pr = %+v", pr)
	}
	if got := len(f.runs()); got != 1 {
		t.Fatalf("runs = %d", got)
	}
}

func TestDryRunMutatesNothing(t *testing.T) {
	f := newFixture(t, devScript)
	res, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.DryRun || res.Applied != 0 || len(res.Effects) != 1 || res.Effects[0].Kind != core.EffectRunStart {
		t.Fatalf("res = %+v", res)
	}
	if res.Effects[0].Args["node"] != "dev" {
		t.Fatalf("effect = %+v", res.Effects[0])
	}
	if task := f.task(); task.Stage != "in-dev" {
		t.Fatalf("stage = %q", task.Stage)
	}
	sd, _ := statekit.NewStateDir(f.def.Factory.Name)
	if _, err := os.Stat(sd.Root()); !os.IsNotExist(err) {
		t.Fatalf("dry run created the state dir: %v", err)
	}
	if f.pr() != nil {
		t.Fatal("dry run opened a PR")
	}
}

func TestCrashRecoveryAfterJournalLoss(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()
	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	if f.task().Stage != "in-review" || f.pr() == nil {
		t.Fatal("precondition: dev step must have opened the PR and moved to in-review")
	}

	// The journal is lost while the factory is idle.
	sd, _ := statekit.NewStateDir(f.def.Factory.Name)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(sd.File(statekit.DefaultJournalFile) + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}

	// A fresh daemon reconciles purely from tracker and PR facts.
	surf, err := f.reg.NewSurface("local", f.def.Factory.Surfaces["local"])
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- surf.Start(ctx, f.sync(), core.StartOpts{Foreground: true}) }()

	deadline := time.Now().Add(30 * time.Second)
	for !f.task().Closed {
		if time.Now().After(deadline) {
			t.Fatalf("task did not recover; stage %q, pr %+v", f.task().Stage, f.pr())
		}
		time.Sleep(25 * time.Millisecond)
	}
	st, err := surf.Status(ctx, f.def)
	if err != nil || !st.Running || st.PID != os.Getpid() {
		t.Fatalf("status while running = %+v, %v", st, err)
	}
	if err := surf.Start(ctx, f.sync(), core.StartOpts{Foreground: true}); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("second Start must fail on the lock, got %v", err)
	}
	if err := surf.Stop(ctx, f.def, false); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Start did not return after Stop")
	}
	if pr := f.pr(); pr == nil || !pr.Merged {
		t.Fatalf("pr = %+v", pr)
	}
	if st, _ := surf.Status(ctx, f.def); st.Running || st.ActiveRuns != 0 {
		t.Fatalf("status after stop = %+v", st)
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].Node != "review" || runs[0].State != core.RunStateSucceeded {
		t.Fatalf("runs after recovery = %+v (only the review should have run)", runs)
	}
}

func TestStaleActiveRunIsMarkedLostOnStart(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()
	if err := f.surf.Apply(ctx, f.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	sd, _ := statekit.NewStateDir(f.def.Factory.Name)
	j := openSqlite(t, f.reg, sd.File(statekit.DefaultJournalFile))
	ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "run-stale", Factory: "testfactory", Environment: "main", Tracker: "tasks", TaskID: "T-9", Node: "dev", State: core.RunStateRunning})
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	j.Close()
	if st, _ := f.surf.Status(ctx, f.def); st.ActiveRuns != 1 {
		t.Fatalf("status = %+v", st)
	}
	surf, _ := f.reg.NewSurface("local", f.def.Factory.Surfaces["local"])
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- surf.Start(cctx, f.sync(), core.StartOpts{Foreground: true}) }()
	deadline := time.Now().Add(15 * time.Second)
	for {
		st, _ := f.surf.Status(ctx, f.def)
		if st.ActiveRuns == 0 && st.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stale run not cleaned: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range f.runs() {
		if r.RunID == "run-stale" {
			found = r.State == core.RunStateLost
		}
	}
	if !found {
		t.Fatalf("run-stale not lost: %+v", f.runs())
	}
}

// A daemon died after the agent finished and its run.finished was made durable, but before the
// outcome rules ran. On restart the run is finished, not lost, and its outcome moves the task.
func TestDurableRunFinishedIsReplayedAfterRestart(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()
	if err := f.surf.Apply(ctx, f.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	sd, _ := statekit.NewStateDir(f.def.Factory.Name)
	j := openSqlite(t, f.reg, sd.File(statekit.DefaultJournalFile))
	if ok, err := j.ClaimRun(ctx, runtimekit.RunRecord{RunID: "run-done", Factory: "testfactory", Environment: "main", Tracker: "tasks",
		TaskID: "T-1", Node: "dev", State: core.RunStateRunning}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	fin := core.Delivery{
		Event: core.Event{Key: core.EffectKey(core.EventRunFinished, "run-done"), Kind: core.EventRunFinished, Environment: "main", Task: f.ref(),
			Data: map[string]any{"node": "dev", "outcome": "done", "run_id": "run-done", "launch_stage": "in-dev", "run_state": "succeeded"}},
		Run: &core.RunFacts{ActiveRunID: "run-done", Node: "dev", Outcome: "done", AgentRuns: 1},
	}
	if ok, err := j.AcceptEvent(ctx, fin); err != nil || !ok {
		t.Fatalf("accept: %v %v", ok, err)
	}
	j.Close()

	surf, _ := f.reg.NewSurface("local", f.def.Factory.Surfaces["local"])
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- surf.Start(cctx, f.sync(), core.StartOpts{Foreground: true}) }()
	deadline := time.Now().Add(15 * time.Second)
	for f.task().Stage == "in-dev" {
		if time.Now().After(deadline) {
			t.Fatalf("outcome not applied; runs %+v", f.runs())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if st := f.task().Stage; st != "in-review" {
		t.Fatalf("stage = %q, want in-review", st)
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].RunID != "run-done" || runs[0].State != core.RunStateSucceeded || runs[0].Outcome != "done" {
		t.Fatalf("runs = %+v: the finished run must not be lost or redone", runs)
	}
}

// Probe keys restart at nonce 0 in every drive. A second drive with the same probe key must still
// apply its effects: the effect ledger is for durable deliveries only. Step stops after the first
// productive probe, so a probe whose effect was wrongly skipped leaves the task parked.
func TestRepeatedProbeKeyAppliesInEveryDrive(t *testing.T) {
	f := newFixture(t, devScript)
	f.def.Workflow.Stages.Waiting["parked"] = core.WaitingStageSpec{Wait: "false"}
	f.def.Workflow.Rules = append(f.def.Workflow.Rules, core.RawRule{
		ID: "unpark", On: []string{core.EventStageChanged}, When: "task.stage == 'parked'", Do: effects{{"stage.set": "in-review"}},
	})
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		f.writeTask("T-1", "Add main", "parked")
		if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{Step: true}); err != nil {
			t.Fatal(err)
		}
		if st := f.task().Stage; st != "in-review" {
			t.Fatalf("drive %d: stage = %q, want in-review", i+1, st)
		}
	}
}

func TestHygieneFailureDoesNotPush(t *testing.T) {
	cases := map[string]string{
		"factory-dir": `set -e
echo x > feature.txt
mkdir -p .factory && echo oops > .factory/bad
git add feature.txt
git commit -q -m 'feat: x'`,
		"read-only-sibling-edit": `set -e
echo hacked >> ../ro-repo/README.md
echo x > feature.txt
git add feature.txt
git commit -q -m 'feat: x'`,
	}
	for name, script := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, script)
			f.def.Workflow.Stages.Working["in-dev"] = core.WorkingStageSpec{Node: "dev", Timeout: "1h", Evidence: `"head_changed" in extras && extras.head_changed`, NextOnEvidence: "in-review"}
			res, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{})
			if err != nil {
				t.Fatal(err)
			}
			if res == nil {
				t.Fatal("nil result")
			}
			runs := f.runs()
			if len(runs) != 1 {
				t.Fatalf("runs = %+v (a failed run must not be retried within one drive)", runs)
			}
			if r := runs[0]; r.State != core.RunStateFailed || r.Outcome != "failed" || !strings.Contains(r.Note, "hygiene") {
				t.Fatalf("run = %+v", r)
			}
			if got := f.appGit("branch", "--list", "factory/*"); got != "" {
				t.Fatalf("branch was pushed:\n%s", got)
			}
			if f.pr() != nil {
				t.Fatal("a PR was opened")
			}
			if task := f.task(); task.Stage != "in-dev" {
				t.Fatalf("stage = %q", task.Stage)
			}
			if left := f.worktreeLeftovers(); len(left) != 0 {
				t.Fatalf("worktrees not torn down: %v", left)
			}
		})
	}
}

func TestAgentWithoutOutcomeFails(t *testing.T) {
	f := newFixture(t, `echo nothing`)
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].State != core.RunStateFailed || !strings.Contains(runs[0].Note, "outcome") {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestAgentWithoutOutcomeAdvancesOnEvidence(t *testing.T) {
	// Agent commits on the branch and exits 0 without reporting an outcome; stage evidence advances it.
	f := newFixture(t, `echo "hello" > feature.txt && git add feature.txt && git commit -m "add feature"`)
	delete(f.def.Workflow.Nodes, "review")
	ws := f.def.Workflow.Stages.Working["in-dev"]
	ws.Evidence = `"head_changed" in extras && extras.head_changed`
	ws.NextOnEvidence = "in-review"
	f.def.Workflow.Stages.Working["in-dev"] = ws

	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if got := f.task().Stage; got != "in-review" {
		t.Fatalf("stage = %q, want in-review via evidence without an outcome", got)
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].State != core.RunStateSucceeded {
		t.Fatalf("runs = %+v, want 1 succeeded run", runs)
	}
}

func TestMultiWritableReposEvidenceAndSelectivePublish(t *testing.T) {
	// With two writable repos, WorkDir is the workspace root; committing only in the second repo
	// satisfies head_changed and publishes only that modified repo's branch.
	f := newFixture(t, `echo "hello" > lib/feature.txt && git -C lib add feature.txt && git -C lib commit -m "add feature"`)
	delete(f.def.Workflow.Nodes, "review")
	libBare := bareRepo(t, f.root, "lib")
	env := f.def.Factory.Environments["main"]
	env.Repos = append(env.Repos, core.RepoSpec{Name: "lib", URL: libBare, Branch: "main", Write: true})
	f.def.Factory.Environments["main"] = env
	ws := f.def.Workflow.Stages.Working["in-dev"]
	ws.Evidence = `"head_changed" in extras && extras.head_changed`
	ws.NextOnEvidence = "in-review"
	f.def.Workflow.Stages.Working["in-dev"] = ws

	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if got := f.task().Stage; got != "in-review" {
		t.Fatalf("stage = %q, want in-review", got)
	}
	branch := vcs.CanonicalBranch(f.def, "main", f.task())
	if got := git(t, libBare, "branch", "--list", branch); !strings.Contains(got, branch) {
		t.Fatalf("expected pushed branch %q in lib repo, got %q", branch, got)
	}
	if got := git(t, env.Repos[0].URL, "branch", "--list", branch); got != "" {
		t.Fatalf("untouched app repo should not have branch %q, got %q", branch, got)
	}
}

func TestPlanApplyRemoveStatus(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()

	if st, err := f.surf.Status(ctx, f.def); err != nil || st.Deployed {
		t.Fatalf("status before apply = %+v, %v", st, err)
	}
	plan, err := f.surf.Plan(ctx, f.def)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]string{}
	for _, it := range plan.Items {
		kinds[it.Kind] = it.Action
	}
	if plan.Surface != "local" || kinds["state-dir"] != "create" || kinds["journal"] != "create" || kinds["tracker-stages"] != "update" {
		t.Fatalf("plan = %+v", plan)
	}
	sd, _ := statekit.NewStateDir(f.def.Factory.Name)
	if _, err := os.Stat(sd.Root()); !os.IsNotExist(err) {
		t.Fatal("Plan must not write anything")
	}
	if err := f.surf.Apply(ctx, f.def, plan); err != nil {
		t.Fatal(err)
	}
	if owner, err := sd.ReadOwner(); err != nil || owner != f.def.Dir {
		t.Fatalf("owner = %q, %v", owner, err)
	}
	if _, err := os.Stat(sd.File(statekit.DefaultJournalFile)); err != nil {
		t.Fatal(err)
	}
	if err := f.surf.Apply(ctx, f.def, plan); err != nil {
		t.Fatalf("apply must be idempotent: %v", err)
	}
	if plan2, _ := f.surf.Plan(ctx, f.def); plan2.Items[0].Action != "noop" || plan2.Items[1].Action != "noop" {
		t.Fatalf("plan after apply = %+v", plan2)
	}
	if st, _ := f.surf.Status(ctx, f.def); !st.Deployed || st.Running || !strings.Contains(st.Detail, f.def.Dir) {
		t.Fatalf("status = %+v", st)
	}

	other := f.def
	other.Dir = filepath.Join(f.root, "other-checkout")
	if err := f.surf.Apply(ctx, other, plan); err == nil || !strings.Contains(err.Error(), "owned by") {
		t.Fatalf("a different owner must be rejected, got %v", err)
	}
	if _, err := f.surf.Plan(ctx, other); err == nil {
		t.Fatal("plan must reject a different owner")
	}

	// Remove keeps the journal and logs; purge deletes everything.
	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.surf.Remove(ctx, f.def, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sd.File(statekit.DefaultJournalFile)); err != nil {
		t.Fatalf("journal must survive Remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sd.RunDir("x"), "..")); !os.IsNotExist(err) {
		t.Fatalf("runs dir must be removed: %v", err)
	}
	if err := f.surf.Remove(ctx, f.def, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sd.Root()); !os.IsNotExist(err) {
		t.Fatalf("purge left the state dir: %v", err)
	}
	if err := f.surf.Remove(ctx, f.def, true); err != nil {
		t.Fatalf("removing nothing must succeed: %v", err)
	}
}

func TestPlanRejectsInvalidDefinition(t *testing.T) {
	f := newFixture(t, devScript)
	bad := f.def
	bad.Factory.Environments = map[string]core.EnvironmentSpec{"main": {Tracker: "nope"}}
	if _, err := f.surf.Plan(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "unknown tracker") {
		t.Fatalf("err = %v", err)
	}
}

func TestStopWithoutDaemonIsNoop(t *testing.T) {
	f := newFixture(t, devScript)
	if err := f.surf.Stop(context.Background(), f.def, true); err != nil {
		t.Fatal(err)
	}
}

func TestRunTaskUnknownEnvironment(t *testing.T) {
	f := newFixture(t, devScript)
	_, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{Environment: "nope", DryRun: true})
	if err == nil {
		t.Fatal("want error for unknown environment")
	}
}

// memJournal is a minimal in-memory journal used to prove the surface honours SurfaceConfig.Journal.
type memJournal struct {
	mu   sync.Mutex
	runs []runtimekit.RunRecord
}

func (m *memJournal) ClaimRun(_ context.Context, r runtimekit.RunRecord) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs = append(m.runs, r)
	return true, nil
}
func (m *memJournal) UpdateRun(context.Context, core.RunID, runtimekit.RunUpdate) error {
	return nil
}
func (m *memJournal) FinishRun(context.Context, core.RunID, core.RunState, string, string) error {
	return nil
}
func (m *memJournal) GetRun(context.Context, core.RunID) (runtimekit.RunRecord, error) {
	return runtimekit.RunRecord{}, core.ErrNotFound
}
func (m *memJournal) ListRuns(context.Context, int) ([]runtimekit.RunRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]runtimekit.RunRecord(nil), m.runs...), nil
}
func (m *memJournal) ListActiveRuns(ctx context.Context) ([]runtimekit.RunRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []runtimekit.RunRecord
	for _, r := range m.runs {
		if r.Active() {
			out = append(out, r)
		}
	}
	return out, nil
}
func (m *memJournal) CountRuns(context.Context, core.TaskRef) (runtimekit.RunCounts, error) {
	return runtimekit.RunCounts{}, nil
}
func (m *memJournal) AcceptEvent(context.Context, core.Delivery) (bool, error) { return true, nil }
func (m *memJournal) CompleteEvent(context.Context, string) error              { return nil }
func (m *memJournal) ForgetEvent(context.Context, string) error                { return nil }
func (m *memJournal) FailEvent(context.Context, string, string, int) (bool, error) {
	return false, nil
}
func (m *memJournal) PendingEvents(context.Context) ([]core.Delivery, error)      { return nil, nil }
func (m *memJournal) EffectApplied(context.Context, string, string) (bool, error) { return false, nil }
func (m *memJournal) MarkEffectApplied(context.Context, string, string) error     { return nil }
func (m *memJournal) Decision(context.Context, string, string) ([]core.Effect, bool, error) {
	return nil, false, nil
}
func (m *memJournal) StoreDecision(context.Context, string, string, []core.Effect) error { return nil }
func (m *memJournal) Durable() bool                                                      { return true }
func (m *memJournal) Close() error                                                       { return nil }

func TestSurfaceUsesJournalPluginFromConfig(t *testing.T) {
	f := newFixture(t, devScript)
	ctx := context.Background()
	mem := &memJournal{}
	f.reg.RegisterJournal("memory", func(string, core.JournalConfig) (core.DeliveryJournal, error) { return mem, nil })
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Journal = "memory"
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := surf.Apply(ctx, f.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	if _, err := mem.ClaimRun(ctx, runtimekit.RunRecord{RunID: "r1", Tracker: "tasks", TaskID: "T-9", State: core.RunStateRunning}); err != nil {
		t.Fatal(err)
	}
	if st, err := surf.Status(ctx, f.def); err != nil || st.ActiveRuns != 1 {
		t.Fatalf("status = %+v, %v", st, err)
	}
	cfg.Journal = "nope"
	f.def.Factory.Surfaces["local"] = cfg
	if _, err := surf.Plan(ctx, f.def); err == nil || !strings.Contains(err.Error(), `unknown journal "nope"`) {
		t.Fatalf("err = %v", err)
	}
}

// recordingObserver keeps every observation; StartRun hands the run a fixed TRACEPARENT.
type recordingObserver struct {
	core.NopObserver
	mu      sync.Mutex
	ticks   []core.TickObservation
	effects []core.EffectObservation
	stages  []core.StageTransitionObservation
	starts  []core.RunStartObservation
	ends    []core.RunEndObservation
	closed  int
}

const testTraceparent = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"

func (o *recordingObserver) StartTick(ctx context.Context, _ core.TickObservation) (context.Context, func(core.TickObservation)) {
	return ctx, func(obs core.TickObservation) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.ticks = append(o.ticks, obs)
	}
}

func (o *recordingObserver) ObserveEffect(_ context.Context, obs core.EffectObservation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.effects = append(o.effects, obs)
}

func (o *recordingObserver) ObserveStageTransition(_ context.Context, obs core.StageTransitionObservation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stages = append(o.stages, obs)
}

func (o *recordingObserver) StartRun(ctx context.Context, obs core.RunStartObservation) (context.Context, map[string]string, func(core.RunEndObservation)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.starts = append(o.starts, obs)
	return ctx, map[string]string{"TRACEPARENT": testTraceparent}, func(end core.RunEndObservation) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.ends = append(o.ends, end)
	}
}

func (o *recordingObserver) Close(context.Context) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closed++
	return nil
}

func TestRunTaskReportsToObserver(t *testing.T) {
	// Record TRACEPARENT and advance via stage evidence so the in-process "recorder" observer sees
	// the stage transition without invoking the external CLI against a test-only observer name.
	tpFile := filepath.Join(t.TempDir(), "traceparent")
	script := devScript[:strings.LastIndex(devScript, "\n")] + fmt.Sprintf("\nprintf '%%s' \"$TRACEPARENT\" > %q\n", tpFile)
	f := newFixture(t, script)
	f.def.Workflow.Stages.Working["in-dev"] = core.WorkingStageSpec{Node: "dev", Timeout: "1h", Evidence: `"head_changed" in extras && extras.head_changed`, NextOnEvidence: "in-review"}
	rec := &recordingObserver{}
	f.reg.RegisterObserver("recorder", func(string, map[string]any) (core.Observer, error) { return rec, nil })
	f.def.Factory.Config[observerkit.Section] = []observerkit.Spec{{Name: "recorder"}}
	f.setRuntime(func(d *runtimekit.Declared) {
		d.Models = map[string]string{"fast": "test-model-1"}
		dev := d.Agents["dev"]
		dev.Model = "fast"
		d.Agents["dev"] = dev
	})

	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatal(err)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.ticks) == 0 || len(rec.effects) == 0 {
		t.Fatalf("ticks = %d, effects = %d", len(rec.ticks), len(rec.effects))
	}
	if len(rec.stages) != 1 || rec.stages[0].FromStage != "in-dev" || rec.stages[0].ToStage != "in-review" {
		t.Fatalf("stage transitions = %+v", rec.stages)
	}
	if len(rec.starts) != 1 || len(rec.ends) != 1 {
		t.Fatalf("starts = %d, ends = %d", len(rec.starts), len(rec.ends))
	}
	start, end := rec.starts[0], rec.ends[0]
	if start.Stage != "in-dev" || start.Node != "dev" || start.Agent != "dev" || start.Model != "test-model-1" || start.Harness != "shell" {
		t.Fatalf("start = %+v", start)
	}
	if end.RunID != start.RunID || end.Stage != "in-dev" || end.Agent != "dev" || end.Model != "test-model-1" || end.Harness != "shell" ||
		end.State != core.RunStateSucceeded || end.ExitCode != 0 || end.Duration <= 0 || end.Err != "" {
		t.Fatalf("end = %+v", end)
	}
	gotTP, err := os.ReadFile(tpFile)
	if err != nil || string(gotTP) != testTraceparent {
		t.Fatalf("agent saw TRACEPARENT %q (err %v), want %q", gotTP, err, testTraceparent)
	}
	if rec.closed != 1 {
		t.Fatalf("observer closed %d times", rec.closed)
	}

	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	j := openSqlite(t, f.reg, sd.File(statekit.DefaultJournalFile))
	defer j.Close()
	r, err := j.GetRun(context.Background(), start.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Stage != "in-dev" || r.Agent != "dev" || r.Model != "test-model-1" || r.Harness != "shell" {
		t.Fatalf("journal run = %+v", r)
	}
}

func TestFailedRunReportsToObserver(t *testing.T) {
	f := newFixture(t, "echo boom >&2; exit 3")
	rec := &recordingObserver{}
	f.reg.RegisterObserver("recorder", func(string, map[string]any) (core.Observer, error) { return rec, nil })
	f.def.Factory.Config[observerkit.Section] = []observerkit.Spec{{Name: "recorder"}}

	_, _ = f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{Step: true})

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.ends) != 1 {
		t.Fatalf("ends = %d", len(rec.ends))
	}
	if end := rec.ends[0]; end.State != core.RunStateFailed || end.Outcome != "failed" || end.ExitCode != 3 || end.Err == "" {
		t.Fatalf("end = %+v", end)
	}
	if rec.closed != 1 {
		t.Fatalf("observer closed %d times", rec.closed)
	}
}

func TestLocalUsageObserverAndSpendCapBlocksNextNode(t *testing.T) {
	// Commit without invoking external factory binary because usage-spy is a test-only in-process observer.
	const commitScript = `set -e
echo 'package main' > main.go
git add main.go
git commit -q -m "add main"
printf '{"type":"result","total_cost_usd":2.50,"usage":{"input_tokens":500,"output_tokens":100}}\n'
`
	f := newFixture(t, commitScript)
	f.def.Workflow.Stages.Working["in-dev"] = core.WorkingStageSpec{Node: "dev", Timeout: "1h", Evidence: `"head_changed" in extras && extras.head_changed`, NextOnEvidence: "in-review"}
	rec := &recordingObserver{}
	f.reg.RegisterObserver("usage-spy", func(string, map[string]any) (core.Observer, error) { return rec, nil })
	f.def.Factory.Config[observerkit.Section] = []observerkit.Spec{{Name: "usage-spy"}}
	f.def.Workflow.Stages.Waiting["blocked"] = core.WaitingStageSpec{Wait: "task.last_human_comment_after_bot"}
	f.def.Workflow.Settings.Limits.MaxCostUSDPerTicket = 2.00
	f.def.Workflow.Settings.Limits.OnExceeded = effects{{"stage.set": "blocked"}}

	ctx := context.Background()
	plan, err := f.surf.Plan(ctx, f.def)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if err := f.surf.Apply(ctx, f.def, plan); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatalf("RunTask: %v", err)
	}

	// Dev ran once, emitted usage to observer, and spend cap blocked review by moving task to blocked.
	rec.mu.Lock()
	runs := append([]core.RunEndObservation(nil), rec.ends...)
	rec.mu.Unlock()
	if len(runs) != 1 {
		t.Fatalf("expected exactly 1 run (review blocked by spend cap), got %d: %+v", len(runs), runs)
	}
	if runs[0].Usage.CostUSD != 2.50 || runs[0].Usage.InputTokens != 500 || runs[0].Usage.OutputTokens != 100 {
		t.Fatalf("observer did not receive parsed usage: %+v", runs[0].Usage)
	}
	if got := f.task().Stage; got != "blocked" {
		t.Fatalf("expected task moved to blocked after spend cap, got stage %q", got)
	}
}

func TestLocalUsageReadsFullLogWhenStdoutTruncated(t *testing.T) {
	// Exceed worktree's 1 MiB LimitedBuffer so the usage event only survives in output.log.
	// Commit without invoking external factory binary because usage-spy is a test-only in-process observer.
	script := `set -e
echo 'package main' > main.go
git add main.go
git commit -q -m "add main"
head -c 1100000 /dev/zero | tr '\0' 'x'
printf '\n{"type":"message_end","message":{"role":"assistant","usage":{"input":400,"output":60,"cost":{"total":0.35}}}}\n'
`
	f := newFixture(t, script)
	f.def.Workflow.Stages.Working["in-dev"] = core.WorkingStageSpec{Node: "dev", Timeout: "1h", Evidence: `"head_changed" in extras && extras.head_changed`, NextOnEvidence: "in-review"}
	rec := &recordingObserver{}
	f.reg.RegisterObserver("usage-spy", func(string, map[string]any) (core.Observer, error) { return rec, nil })
	f.def.Factory.Config[observerkit.Section] = []observerkit.Spec{{Name: "usage-spy"}}

	ctx := context.Background()
	plan, err := f.surf.Plan(ctx, f.def)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if err := f.surf.Apply(ctx, f.def, plan); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{Step: true}); err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	rec.mu.Lock()
	runs := append([]core.RunEndObservation(nil), rec.ends...)
	rec.mu.Unlock()
	if len(runs) != 1 {
		t.Fatalf("expected 1 run, got %d", len(runs))
	}
	u := runs[0].Usage
	if u.InputTokens != 400 || u.OutputTokens != 60 || u.CostUSD < 0.349 || u.CostUSD > 0.351 {
		t.Fatalf("expected usage parsed from full output.log after truncation, got %+v", u)
	}
}

func TestBackgroundStartDaemonizesAndIsIdempotent(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Add main", "done") // keep the daemon idle
	t.Setenv(helperDaemonEnv, "run")
	ctx := context.Background()
	sd, _ := statekit.NewStateDir(f.def.Factory.Name)
	t.Cleanup(func() {
		if pid, ok := sd.ReadLockPID(); ok && pid != os.Getpid() {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	if err := f.surf.Start(ctx, f.sync(), core.StartOpts{}); err != nil {
		t.Fatal(err)
	}
	st, err := f.surf.Status(ctx, f.def)
	if err != nil || !st.Running || st.PID == os.Getpid() || st.PID == 0 {
		t.Fatalf("status after background start = %+v, %v", st, err)
	}
	if err := f.surf.Start(ctx, f.sync(), core.StartOpts{}); err != nil {
		t.Fatalf("second background start must be a no-op: %v", err)
	}
	if st2, _ := f.surf.Status(ctx, f.def); st2.PID != st.PID {
		t.Fatalf("second start replaced daemon %d with %d", st.PID, st2.PID)
	}
	if _, err := os.Stat(filepath.Join(sd.LogsDir(), "daemon.log")); err != nil {
		t.Fatalf("daemon log: %v", err)
	}

	if err := f.surf.Stop(ctx, f.def, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if st, _ := f.surf.Status(ctx, f.def); !st.Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not stop after SIGTERM")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestBackgroundStartReportsEarlyExit(t *testing.T) {
	f := newFixture(t, devScript)
	t.Setenv(helperDaemonEnv, "fail")
	err := f.surf.Start(context.Background(), f.sync(), core.StartOpts{})
	if err == nil || !strings.Contains(err.Error(), "boom: helper daemon refused") || !strings.Contains(err.Error(), "daemon.log") {
		t.Fatalf("err = %v", err)
	}
}

func TestParallelImplementWaitForAllAndSelect(t *testing.T) {
	f := newFixture(t, devScript)
	syncDir := t.TempDir()

	// Both candidates prove true parallel execution via a file rendezvous, then push distinct branches.
	candScript := func(self, peer, file, content string) string {
		return fmt.Sprintf(`set -e
touch %q/%s.started
i=0
while [ ! -f %q/%s.started ]; do
  i=$((i+1))
  [ "$i" -lt 100 ] || { echo "peer %s never started concurrently" >&2; exit 1; }
  sleep 0.05
done
echo %q > %s
git add %s
git commit -q -m 'cand %s'
factory outcome done --note 'candidate %s'`,
			syncDir, self, syncDir, peer, peer, content, file, file, self, self)
	}
	selectScript := `set -e
git fetch origin factory/t-1-add-main--impl-a factory/t-1-add-main--impl-b
git checkout origin/factory/t-1-add-main--impl-a -- a.txt
git checkout origin/factory/t-1-add-main--impl-b -- b.txt
git add a.txt b.txt
git commit -q -m 'graft a and b'
factory outcome done --note 'selected and grafted'`

	f.setAgent("dev-a", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": candScript("a", "b", "a.txt", "from-a")}})
	f.setAgent("dev-b", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": candScript("b", "a", "b.txt", "from-b")}})
	f.setAgent("selector", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": selectScript}})

	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{
			Final: []string{"done"},
			Working: map[string]core.WorkingStageSpec{
				"in-dev":        {Node: "impl-a", Timeout: "1h"},
				"in-dev-select": {Node: "select-impl", Timeout: "1h"},
			},
		},
		Rules: []core.RawRule{{
			ID:   "join-all",
			On:   []string{trackerkit.EventLabelAdded},
			When: `task.stage == "in-dev" && hasLabel("done:a") && hasLabel("done:b")`,
			Do:   effects{{"stage.set": "in-dev-select"}},
		}},
		Nodes: map[string]core.NodeSpec{
			"impl-a": {
				Agent: "dev-a", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev" && !hasLabel("done:a")`,
				Config: map[string]any{"output": "push-to-source"}, Settings: map[string]any{"branch_pattern": "factory/{ticket}-{slug}--{node}"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:a"}}}},
			},
			"impl-b": {
				Agent: "dev-b", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev" && !hasLabel("done:b")`,
				Config: map[string]any{"output": "push-to-source"}, Settings: map[string]any{"branch_pattern": "factory/{ticket}-{slug}--{node}"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:b"}}}},
			},
			"select-impl": {
				Agent: "selector", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev-select"`,
				Config: map[string]any{"output": "create-pr"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{
					{"label.unset": "done:a"},
					{"label.unset": "done:b"},
					{"stage.set": "done"},
				}}},
			},
		},
	}

	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	task := f.task()
	if task.Stage != "done" || trackerkit.HasLabel(task, "done:a") || trackerkit.HasLabel(task, "done:b") {
		t.Fatalf("task = stage %q labels %v", task.Stage, trackerkit.Labels(task))
	}
	pr := f.pr()
	if pr == nil || pr.Number != 1 {
		t.Fatalf("expected PR #1 on canonical branch, got %+v", pr)
	}
	if got := f.appGit("show", "factory/t-1-add-main:a.txt"); got != "from-a" {
		t.Fatalf("a.txt = %q", got)
	}
	if got := f.appGit("show", "factory/t-1-add-main:b.txt"); got != "from-b" {
		t.Fatalf("b.txt = %q", got)
	}
	runs := f.runs()
	if len(runs) != 3 {
		t.Fatalf("expected 3 runs, got %+v", runs)
	}
	for _, r := range runs {
		if r.State != core.RunStateSucceeded {
			t.Fatalf("run %s state = %s (%s)", r.Node, r.State, r.Note)
		}
	}
	if left := f.worktreeLeftovers(); len(left) != 0 {
		t.Fatalf("worktrees not torn down: %v", left)
	}
}

func TestParallelRaceWaitForFirstCancelsSibling(t *testing.T) {
	f := newFixture(t, devScript)
	f.setAgent("fast", runtimekit.AgentSpec{
		Role: "dev", Harness: "shell",
		Settings: map[string]any{"command": `factory outcome done`},
	})
	f.setAgent("slow", runtimekit.AgentSpec{
		Role: "dev", Harness: "shell",
		Settings: map[string]any{"command": `sleep 30; factory outcome done`},
	})
	f.setAgent("selector", runtimekit.AgentSpec{
		Role: "dev", Harness: "shell",
		Settings: map[string]any{"command": `factory outcome done`},
	})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{
			Final: []string{"done"},
			Working: map[string]core.WorkingStageSpec{
				"in-dev":        {Node: "fast", Timeout: "1h"},
				"in-dev-select": {Node: "select", Timeout: "1h"},
			},
		},
		Rules: []core.RawRule{{
			ID:   "first-wins",
			On:   []string{trackerkit.EventLabelAdded},
			When: `task.stage == "in-dev" && (hasLabel("done:fast") || hasLabel("done:slow"))`,
			Do:   effects{{"stage.set": "in-dev-select"}},
		}},
		Nodes: map[string]core.NodeSpec{
			"fast": {
				Agent: "fast", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:fast"}}}},
			},
			"slow": {
				Agent: "slow", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:slow"}}}},
			},
			"select": {
				Agent: "selector", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev-select"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}},
			},
		},
	}

	start := time.Now()
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("race took %s; slow sibling was not cancelled", elapsed)
	}
	if task := f.task(); task.Stage != "done" {
		t.Fatalf("stage = %q, want done", task.Stage)
	}
	byNode := map[string]runtimekit.RunRecord{}
	for _, r := range f.runs() {
		byNode[r.Node] = r
	}
	if byNode["fast"].State != core.RunStateSucceeded || byNode["select"].State != core.RunStateSucceeded {
		t.Fatalf("runs = %+v", byNode)
	}
	if slow, ok := byNode["slow"]; ok && slow.State != core.RunStateCancelled {
		t.Fatalf("slow sibling must be cancelled if claimed, got %+v", slow)
	}
	if left := f.worktreeLeftovers(); len(left) != 0 {
		t.Fatalf("worktrees not torn down: %v", left)
	}
}

func TestParallelExceedingMaxParallelDoesNotDeadlock(t *testing.T) {
	f := newFixture(t, devScript)
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Config = maps.Clone(cfg.Config)
	cfg.Config["max_parallel"] = 1
	f.def.Factory.Surfaces["local"] = cfg
	var err error
	if f.surf, err = f.reg.NewSurface("local", cfg); err != nil {
		t.Fatal(err)
	}
	f.setAgent("a", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": `factory outcome done`}})
	f.setAgent("b", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": `factory outcome done`}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{
			Final:   []string{"done"},
			Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "a", Timeout: "1h"}},
		},
		Rules: []core.RawRule{{
			ID:   "join",
			On:   []string{trackerkit.EventLabelAdded},
			When: `task.stage == "in-dev" && hasLabel("done:a") && hasLabel("done:b")`,
			Do:   effects{{"stage.set": "done"}},
		}},
		Nodes: map[string]core.NodeSpec{
			"a": {Agent: "a", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev" && !hasLabel("done:a")`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:a"}}}}},
			"b": {Agent: "b", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev" && !hasLabel("done:b")`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:b"}}}}},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if task := f.task(); task.Stage != "done" {
		t.Fatalf("stage = %q, want done", task.Stage)
	}
	if len(f.runs()) != 2 {
		t.Fatalf("runs = %+v", f.runs())
	}
}

func TestQueuedRunHonorsHumanLeaseAcquiredWhileWaiting(t *testing.T) {
	f := newFixture(t, devScript)
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Config = maps.Clone(cfg.Config)
	cfg.Config["max_parallel"] = 1
	f.def.Factory.Surfaces["local"] = cfg
	var err error
	if f.surf, err = f.reg.NewSurface("local", cfg); err != nil {
		t.Fatal(err)
	}
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	// Whichever candidate acquires the sole semaphore slot first writes a human lease for T-1.
	// The second candidate is already queued on the semaphore and must stop once it gets the slot.
	leaseFile := filepath.Join(sd.LeasesDir(), "tasks--t-1.json")
	script := fmt.Sprintf(`set -e
mkdir -p %q
printf '{"lease_id":"l1","factory":"testfactory","tracker":"tasks","task_id":"T-1"}\n' > %q
factory outcome done`, sd.LeasesDir(), leaseFile)

	f.setAgent("a", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": script}})
	f.setAgent("b", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": script}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{
			Final:   []string{"done"},
			Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "a", Timeout: "1h"}},
		},
		Nodes: map[string]core.NodeSpec{
			"a": {Agent: "a", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev" && !hasLabel("done:a")`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:a"}}}}},
			"b": {Agent: "b", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev" && !hasLabel("done:b")`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:b"}}}}},
		},
	}

	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if runs := f.runs(); len(runs) != 1 {
		t.Fatalf("expected second queued node to yield to human lease (1 run total), got %d: %+v", len(runs), runs)
	}
}

// fakeSource is an EventSource that emits its events in order as soon as it runs. When next is set,
// it waits for a value on next before each event after the first.
type fakeSource struct {
	ran  chan struct{}
	evs  []core.Event
	next chan struct{}
}

func (s *fakeSource) Name() string { return "fake" }

func (s *fakeSource) Run(ctx context.Context, emit func(core.Event) error) error {
	close(s.ran)
	for i, ev := range s.evs {
		if i > 0 && s.next != nil {
			select {
			case <-s.next:
			case <-ctx.Done():
				return nil
			}
		}
		_ = emit(ev)
	}
	<-ctx.Done()
	return nil
}

func registerFakeSource(reg *core.Registry, src *fakeSource) {
	core.RegisterEventSource(reg, "fake", func(core.Definition, map[string]any) (core.EventSource, error) { return src, nil })
	core.RegisterEventProducer(reg, "fake", func(core.Definition, string, map[string]any) []string {
		kinds := make([]string, 0, len(src.evs))
		for _, ev := range src.evs {
			kinds = append(kinds, ev.Kind)
		}
		return kinds
	})
}

func TestEventSourceEventDrivesTaskOnStart(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Add main", "waiting")
	f.setAgent("hook", runtimekit.AgentSpec{Role: "dev", Harness: "shell",
		Settings: map[string]any{"command": `factory outcome done`}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{
			Final:   []string{"done"},
			Waiting: map[string]core.WaitingStageSpec{"waiting": {Wait: "false"}},
		},
		Nodes: map[string]core.NodeSpec{
			// Only the webhook wakes this node: the daemon's own poll and reconcile never start it.
			"hook": {Agent: "hook", On: []string{triggerkit.EventWebhook}, When: `task.stage == "waiting"`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
		},
	}
	src := &fakeSource{ran: make(chan struct{}), evs: []core.Event{{Key: "hook-1", Kind: triggerkit.EventWebhook, Task: f.ref()}}}
	registerFakeSource(f.reg, src)
	core.RegisterEventSource(f.reg, "absent", func(core.Definition, map[string]any) (core.EventSource, error) { return nil, nil })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.surf.Start(ctx, f.sync(), core.StartOpts{Foreground: true}) }()
	deadline := time.Now().Add(15 * time.Second)
	for f.task().Stage != "done" || succeeded(f.runs(), "hook", "T-1") != 1 {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("event did not drive the task: stage %q, runs %+v", f.task().Stage, f.runs())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-src.ran:
	default:
		t.Fatal("event source never ran")
	}
	runs := f.runs()
	if len(runs) != 1 || runs[0].Node != "hook" || runs[0].State != core.RunStateSucceeded {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestRunCancelEffectCancelsActiveRun(t *testing.T) {
	f := newFixture(t, devScript)
	syncDir := t.TempDir()
	f.setAgent("slow", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": fmt.Sprintf(
		`touch %q/slow.started; sleep 30; factory outcome done`, syncDir)}})
	// fast finishes only once slow is running, so run.cancel always hits a live run.
	f.setAgent("fast", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": fmt.Sprintf(`i=0
while [ ! -f %q/slow.started ]; do i=$((i+1)); [ "$i" -lt 200 ] || exit 1; sleep 0.05; done
factory outcome done`, syncDir)}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{
			Final:   []string{"done"},
			Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "fast", Timeout: "1h"}},
		},
		Rules: []core.RawRule{{
			ID: "stop-slow", On: []string{trackerkit.EventLabelAdded}, When: `hasLabel("done:fast") && !hasLabel("slow-cancelled")`,
			Do: effects{{"run.cancel": map[string]any{"node": "slow"}}, {"label.set": "slow-cancelled"}},
		}},
		Nodes: map[string]core.NodeSpec{
			"fast": {Agent: "fast", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev" && !hasLabel("done:fast")`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:fast"}}}}},
			"slow": {Agent: "slow", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev" && !hasLabel("done:fast")`, Config: map[string]any{"output": "read-only"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "done:slow"}}}}},
		},
	}

	start := time.Now()
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Fatalf("run.cancel did not stop the slow run (took %s)", elapsed)
	}
	byNode := map[string]runtimekit.RunRecord{}
	for _, r := range f.runs() {
		byNode[r.Node] = r
	}
	if byNode["fast"].State != core.RunStateSucceeded || byNode["slow"].State != core.RunStateCancelled {
		t.Fatalf("runs = %+v", byNode)
	}
	if task := f.task(); task.Stage != "in-dev" || trackerkit.HasLabel(task, "done:slow") {
		t.Fatalf("task = stage %q labels %v", task.Stage, trackerkit.Labels(task))
	}
	if left := f.worktreeLeftovers(); len(left) != 0 {
		t.Fatalf("worktrees not torn down: %v", left)
	}
}

func TestPushToNewBranchPushesPrefixedBranchWithoutPR(t *testing.T) {
	f := newFixture(t, devScript)
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{
			Final:   []string{"done"},
			Working: map[string]core.WorkingStageSpec{"in-dev": {Node: "dev", Timeout: "1h"}},
		},
		Nodes: map[string]core.NodeSpec{
			"dev": {Agent: "dev", On: []string{core.EventStageChanged}, When: `task.stage == "in-dev"`,
				Config:   map[string]any{"output": "push-to-new-branch", "results_branch_prefix": "results/"},
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
		},
	}
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if task := f.task(); task.Stage != "done" {
		t.Fatalf("stage = %q, runs %+v", task.Stage, f.runs())
	}
	if got := f.appGit("show", "results/t-1-add-main:main.go"); got != "package main" {
		t.Fatalf("main.go on results branch = %q", got)
	}
	if got := f.appGit("branch", "--list", "factory/*"); got != "" {
		t.Fatalf("the default run branch was pushed:\n%s", got)
	}
	v, err := vcs.NewAdapter(f.reg, "git", vcsProvider(f, "git"))
	if err != nil {
		t.Fatal(err)
	}
	if pr, err := v.ReadPR(context.Background(), f.def.Factory.Environments["main"].Repos[0], "results/t-1-add-main"); err != nil || pr != nil {
		t.Fatalf("push-to-new-branch must not open a PR: %+v, %v", pr, err)
	}
}

const doneScript = `factory outcome done`

// runDaemon runs the foreground daemon with src as its only extra event source until cond holds.
func runDaemon(t *testing.T, f *fixture, src *fakeSource, what string, cond func([]runtimekit.RunRecord) bool) []runtimekit.RunRecord {
	t.Helper()
	registerFakeSource(f.reg, src)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.surf.Start(ctx, f.sync(), core.StartOpts{Foreground: true}) }()
	select { // sources start once the journal exists
	case <-src.ran:
	case err := <-done:
		t.Fatalf("daemon exited: %v", err)
	}
	deadline := time.Now().Add(time.Minute) // enough for a long process on a busy machine
	for runs := f.runs(); !cond(runs); runs = f.runs() {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("%s: runs %+v", what, runs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return f.runs()
}

func succeeded(runs []runtimekit.RunRecord, node, taskID string) int {
	n := 0
	for _, r := range runs {
		if r.Node == node && r.TaskID == taskID && r.State == core.RunStateSucceeded {
			n++
		}
	}
	return n
}

// slowPoll rebuilds the surface with a poll interval long enough that only the startup pass runs.
func (f *fixture) slowPoll() {
	f.t.Helper()
	cfg := f.def.Factory.Surfaces["local"]
	cfg.Config = maps.Clone(cfg.Config)
	cfg.Config["poll_interval"] = "1h"
	surf, err := f.reg.NewSurface("local", cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	f.surf = surf
}

func TestNodeCronTickRunsOnlyThatNode(t *testing.T) {
	f := newFixture(t, devScript)
	f.slowPoll()
	f.writeTask("T-1", "Add main", "done") // not active yet: the startup pass drives nothing
	f.setAgent("bot", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Waiting: map[string]core.WaitingStageSpec{"idle": {Wait: "false"}}},
		Nodes: map[string]core.NodeSpec{
			"hourly": {Agent: "bot", Config: map[string]any{"schedule": "0 * * * *", "output": "read-only"}},
			"daily":  {Agent: "bot", Config: map[string]any{"schedule": "0 0 * * *", "output": "read-only"}},
		},
	}
	// The first event runs once the startup pass is over; then the task turns active and hourly fires.
	src := &fakeSource{ran: make(chan struct{}), next: make(chan struct{}, 1), evs: []core.Event{
		{Key: "warmup", Kind: triggerkit.EventWebhook, Data: map[string]any{"webhook": "none"}},
		{Key: "cron-hourly", Kind: core.EventScheduleTick, Data: map[string]any{"node": "hourly", "schedule": "0 * * * *"}},
	}}
	started := time.Now()
	runs := runDaemon(t, f, src, "hourly did not run", func(r []runtimekit.RunRecord) bool {
		// Let the startup pass finish with the task still final, then make it active and fire hourly.
		if len(src.next) == 0 && time.Since(started) > 300*time.Millisecond && f.task().Stage == "done" {
			f.writeTask("T-1", "Add main", "idle")
			src.next <- struct{}{}
		}
		return succeeded(r, "hourly", "") == 1
	})
	time.Sleep(200 * time.Millisecond) // a wrongly spawned reconcile would have claimed its runs by now
	for _, r := range append(runs, f.runs()...) {
		if r.Node == "daily" || r.TaskID != "" {
			t.Fatalf("a node-specific tick ran more than its node: %+v", r)
		}
	}
}

func TestTasklessWebhooksRunEveryTime(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Add main", "done")
	f.def.Factory.Config["webhooks"] = map[string]any{"deploy": map[string]any{}}
	f.setAgent("bot", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}},
		Nodes:  map[string]core.NodeSpec{"hook": {Agent: "bot", Config: map[string]any{"webhook": "deploy", "output": "read-only"}}},
	}
	now := time.Now().UTC()
	src := &fakeSource{ran: make(chan struct{}), next: make(chan struct{}, 1), evs: []core.Event{
		triggerkit.ParseWebhookEvent("deploy", map[string]any{}, "deploy-1", now),
		triggerkit.ParseWebhookEvent("deploy", map[string]any{}, "deploy-2", now),
	}}
	sent := false
	runs := runDaemon(t, f, src, "second webhook did not run", func(r []runtimekit.RunRecord) bool {
		if n := succeeded(r, "hook", ""); n == 1 && !sent { // the second delivery comes after the first run ends
			sent = true
			src.next <- struct{}{}
		}
		return succeeded(r, "hook", "") == 2
	})
	if n := succeeded(runs, "hook", ""); n != 2 {
		t.Fatalf("hook ran %d times, want 2: %+v", n, runs)
	}
}

func TestBranchEventBindsToTaskOfThatPRBranch(t *testing.T) {
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Add main", "waiting")
	f.setAgent("bot", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": doneScript}})
	f.def.Workflow = core.WorkflowConfig{
		Stages: core.StagesConfig{Final: []string{"done"}, Waiting: map[string]core.WaitingStageSpec{"waiting": {Wait: "false"}}},
		Nodes: map[string]core.NodeSpec{
			// Probes carry no branch, so only the bound push event can start this node.
			"onpush": {Agent: "bot", On: []string{vcs.EventPRPush}, Config: map[string]any{"output": "read-only"},
				When:     `task.stage == "waiting" && event.branch == "factory/t-1-add-main"`,
				Outcomes: map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": "done"}}}}},
		},
	}
	src := &fakeSource{ran: make(chan struct{}), evs: []core.Event{
		{Key: "push-1", Kind: vcs.EventPRPush, Data: map[string]any{"branch": "factory/t-1-add-main"}},
	}}
	runs := runDaemon(t, f, src, "push did not drive the task", func([]runtimekit.RunRecord) bool { return f.task().Stage == "done" })
	if len(runs) != 1 || runs[0].Node != "onpush" || runs[0].TaskID != "T-1" {
		t.Fatalf("runs = %+v", runs)
	}
}

// Journal is the full journal the local surface needs; test wrappers embed it.
type Journal interface {
	core.DeliveryJournal
	runtimekit.RunStore
}

func fullJournal(j core.DeliveryJournal) Journal {
	fj, _ := j.(Journal)
	return fj
}

func openSqlite(t testing.TB, reg *core.Registry, path string) Journal {
	t.Helper()
	j, err := reg.NewJournal("sqlite", core.JournalConfig{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return j.(Journal)
}

func vcsProvider(f *fixture, name string) core.ProviderConfig {
	m, _ := vcs.Providers(f.def.Factory)
	return m[name]
}

func setVCSProvider(f *fixture, name string, pc core.ProviderConfig) {
	m, _ := vcs.Providers(f.def.Factory)
	m[name] = pc
	f.def.Factory.Config["vcs"] = m
}

func TestCommitUsesLocalGitConfigOrDefaultsGit(t *testing.T) {
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "")
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	globalCfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(globalCfg, []byte("[user]\n\tname = Local Dev\n\temail = local@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalCfg)

	runCommit := func(t *testing.T, tweak func(d *runtimekit.Declared)) string {
		t.Helper()
		f := newFixture(t, devScript)
		delete(f.def.Workflow.Nodes, "review")
		if tweak != nil {
			f.setRuntime(tweak)
		}
		if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
			t.Fatalf("RunTask: %v", err)
		}
		return f.appGit("log", "-1", "--format=%an|%ae|%cn|%ce", "factory/t-1-add-main")
	}

	t.Run("local git config used by default", func(t *testing.T) {
		got := runCommit(t, nil)
		if want := "Local Dev|local@example.com|Local Dev|local@example.com"; got != want {
			t.Fatalf("commit identity = %q, want %q", got, want)
		}
	})

	t.Run("defaults.git overrides local git config", func(t *testing.T) {
		got := runCommit(t, func(rk *runtimekit.Declared) {
			rk.Defaults.Git = runtimekit.GitIdentity{Name: "Factory Bot", Email: "bot@example.com"}
		})
		if want := "Factory Bot|bot@example.com|Factory Bot|bot@example.com"; got != want {
			t.Fatalf("commit identity = %q, want %q", got, want)
		}
	})

	t.Run("agent env overrides defaults.git", func(t *testing.T) {
		got := runCommit(t, func(rk *runtimekit.Declared) {
			rk.Defaults.Git = runtimekit.GitIdentity{Name: "Factory Bot", Email: "bot@example.com"}
			ag := rk.Agents["dev"]
			ag.Env = map[string]runtimekit.EnvVarSpec{"GIT_AUTHOR_NAME": {Value: "Agent Author"}}
			rk.Agents["dev"] = ag
		})
		if want := "Agent Author|bot@example.com|Factory Bot|bot@example.com"; got != want {
			t.Fatalf("commit identity = %q, want %q", got, want)
		}
	})
}
