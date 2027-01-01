package pod

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func specFor(t *testing.T, id string, repos ...core.RepoSpec) runtimekit.WorkspaceSpec {
	t.Helper()
	state := t.TempDir()
	run := filepath.Join(state, "runs", id)
	return runtimekit.WorkspaceSpec{
		FactoryName: "fx", RunID: core.RunID(id), Branch: "factory/t-1", StateDir: state, TaskKey: "env-t1",
		Environment: core.EnvironmentSpec{Repos: repos},
		SkillsDir:   filepath.Join(run, "skills"), ConfigDir: filepath.Join(run, "config"),
		DefinitionDir: t.TempDir(),
	}
}

func newExec(t *testing.T, cfg kubekit.PodConfig, k *fakeKube) *Executor {
	t.Helper()
	if cfg.Image == "" {
		cfg.Image = "img"
	}
	e, err := NewWithRunner("fx", cfg, nil, k.run)
	if err != nil {
		t.Fatal(err)
	}
	e.retryDelay, e.policyWait = time.Millisecond, 0
	k.listIDs = func() []string {
		var ids []string
		for _, id := range e.book.IDs() {
			ids = append(ids, string(id))
		}
		return ids
	}
	return e
}

func TestPodKittest(t *testing.T) {
	kittest.Run(t, func(t *testing.T) kittest.Harness {
		k := newFakeKube(t)
		k.isLong = func(name string) bool { return strings.Contains(name, "kt-2") || strings.Contains(name, "kt-3") }
		e := newExec(t, kubekit.PodConfig{}, k)
		return kittest.Harness{
			Executor:    e,
			Spec:        func(id core.RunID) runtimekit.WorkspaceSpec { return specFor(t, string(id)) },
			RunCmd:      func(runtimekit.Workspace) runtimekit.AgentCmd { return runtimekit.AgentCmd{Binary: "true"} },
			LongCmd:     func(runtimekit.Workspace) runtimekit.AgentCmd { return runtimekit.AgentCmd{Binary: "sleep"} },
			ReleaseLong: func(id core.RunID) { k.release(podName("fx", string(id))) },
		}
	})
}

func TestRunLifecycleCopiesFilesAndKeepsSecretsOffTheCommandLine(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	t.Setenv("HOST_TOKEN", "s3cr3t-value")
	e := newExec(t, kubekit.PodConfig{Config: common.Config{Secrets: map[string]string{"API_KEY": "HOST_TOKEN"}, Env: []string{"PLAIN=1"}}, FactoryImage: "orch:1"}, k)
	sp := specFor(t, "run-1", core.RepoSpec{Name: "app", URL: "https://example.com/app.git", Write: true})
	if err := os.MkdirAll(sp.ConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sp.ConfigDir, "agent.json"), []byte("cfg"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	var seen strings.Builder
	cmd := runtimekit.AgentCmd{Binary: "agent", Args: []string{"--flag"}, Env: map[string]string{"FACTORY_RUN_ID": "run-1"}, Stdout: &seen}
	h, err := e.Start(ctx, ws, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if h.ExternalID != "factory-fx-run-1" {
		t.Fatalf("external id %q", h.ExternalID)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if out.State != core.RunStateSucceeded {
		t.Fatalf("out = %+v", out)
	}
	if want := "hello from factory-fx-run-1\nsecond line\n"; out.Stdout != want || seen.String() != want {
		t.Fatalf("stdout = %q, sink = %q", out.Stdout, seen.String())
	}
	for _, c := range k.callStrings() {
		if strings.Contains(c, "s3cr3t-value") {
			t.Fatalf("secret on a command line: %s", c)
		}
	}
	p := k.pod("factory-fx-run-1")
	envFile := p.uploadData[strings.TrimPrefix(envPath(ws), "/")]
	for _, want := range []string{"export API_KEY='s3cr3t-value'\n", "export PLAIN='1'\n", "export FACTORY_RUN_ID="} {
		if !strings.Contains(envFile, want) {
			t.Errorf("env file lacks %q:\n%s", want, envFile)
		}
	}
	if got := p.uploadData[strings.TrimPrefix(ws.ConfigDir, "/")+"/agent.json"]; got != "cfg" {
		t.Errorf("config dir not copied: %q", got)
	}
	if run := p.uploadData[strings.TrimPrefix(launcherPath(ws), "/")]; !strings.Contains(run, "exec 'agent' '--flag'") || !strings.Contains(run, "/opt/factory/bin") {
		t.Errorf("launcher:\n%s", run)
	}
	manifest := p.manifest["spec"].(map[string]any)
	if manifest["automountServiceAccountToken"] != false || len(manifest["initContainers"].([]any)) != 1 {
		t.Errorf("manifest spec: %+v", manifest)
	}
	if err := e.Teardown(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
	if k.pod("factory-fx-run-1") != nil {
		t.Fatal("pod remains after Teardown")
	}
}

func TestCollectReconnectsAfterDroppedStream(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	k.failFollows = 3
	e := newExec(t, kubekit.PodConfig{}, k)
	ws, err := e.Prepare(ctx, specFor(t, "r"))
	if err != nil {
		t.Fatal(err)
	}
	var seen strings.Builder
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x", Stdout: &seen}); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateSucceeded {
		t.Fatalf("Collect = %+v, %v", out, err)
	}
	want := "hello from factory-fx-r\nsecond line\n"
	if out.Stdout != want || seen.String() != want {
		t.Fatalf("output after reconnects = %q / %q, want %q exactly once", out.Stdout, seen.String(), want)
	}
	if n := k.countCalls("#op:follow"); n != 4 {
		t.Fatalf("follow calls = %d, want 4", n)
	}
}

func TestCollectBringsTheReportsOfTheAgentHome(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	const line = `{"kind":"outcome","name":"done"}` + "\n"
	k.shellOut = func(_, script string) (string, error) {
		if strings.HasPrefix(script, "#op:reports") {
			return line, nil
		}
		return "", nil
	}
	e := newExec(t, kubekit.PodConfig{}, k)
	spec := specFor(t, "r")
	if err := os.MkdirAll(spec.ConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ws, _ := e.Prepare(ctx, spec)
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Collect(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(spec.ConfigDir, runtimekit.RunReportsFile)); err != nil || string(b) != line {
		t.Fatalf("reports on the host = %q, %v", b, err)
	}
}

func TestCollectGivesUpWhenStreamNeverRecovers(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	k.failFollows = 1 << 20
	e := newExec(t, kubekit.PodConfig{}, k)
	ws, _ := e.Prepare(ctx, specFor(t, "r"))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	// the fake delivers half of what is left on every try, so progress continues until all is sent
	// and then stalls with empty data: that is the case we bound
	if _, err := e.Collect(ctx, ws); err == nil || !strings.Contains(err.Error(), "follow agent log") {
		t.Fatalf("err = %v", err)
	}
}

func TestCollectTimeoutKillsAgent(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	k.isLong = func(string) bool { return true }
	e := newExec(t, kubekit.PodConfig{Config: common.Config{TimeoutSec: 1}}, k)
	ws, _ := e.Prepare(ctx, specFor(t, "r"))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	out, err := e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateFailed || out.ExitCode != -1 || !strings.Contains(out.Stderr, "timed out after 1s") {
		t.Fatalf("Collect = %+v, %v", out, err)
	}
	if k.countCalls("#op:stop") != 1 {
		t.Fatal("agent was not stopped")
	}
}

func TestCollectReturnsLostWhenPodVanishes(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	k.isLong = func(string) bool { return true }
	e := newExec(t, kubekit.PodConfig{}, k)
	ws, _ := e.Prepare(ctx, specFor(t, "r"))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	k.deletePodNow("factory-fx-r")
	out, err := e.Collect(ctx, ws)
	if err != nil || out.State != core.RunStateLost {
		t.Fatalf("Collect = %+v, %v", out, err)
	}
}

func TestCollectCallerCancelLeavesAgentRunning(t *testing.T) {
	k := newFakeKube(t)
	k.isLong = func(string) bool { return true }
	e := newExec(t, kubekit.PodConfig{}, k)
	ws, _ := e.Prepare(context.Background(), specFor(t, "r"))
	if _, err := e.Start(context.Background(), ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := e.Collect(ctx, ws); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if k.countCalls("#op:stop") != 0 || k.pod("factory-fx-r") == nil {
		t.Fatal("a cancelled Collect must not touch the agent")
	}
}

func TestStartFailureDeletesCreatedPod(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	k.shellOut = func(string, string) (string, error) { return "", nil }
	e := newExec(t, kubekit.PodConfig{}, k)
	repo := core.RepoSpec{Name: "app", URL: "u", Write: true}
	ws, _ := e.Prepare(ctx, specFor(t, "r", repo))
	e.run = func(ctx context.Context, c kubekit.Call) (kubekit.Result, error) {
		if strings.Contains(strings.Join(c.Args, " "), "git clone") {
			return kubekit.Result{}, errors.New("clone failed")
		}
		return k.run(ctx, c)
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err == nil || !strings.Contains(err.Error(), "checkout in pod") {
		t.Fatalf("err = %v", err)
	}
	if k.pod("factory-fx-r") != nil {
		t.Fatal("pod leaked after a failed start")
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err == nil {
		t.Fatal("start must still fail")
	}
}

func TestReusedPodLifecycle(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	e := newExec(t, kubekit.PodConfig{Config: common.Config{Checkout: "container", Reuse: true, ReuseTTL: "1h"}}, k)
	e.now = func() time.Time { return now }
	repo := core.RepoSpec{Name: "app", URL: "u", Write: true}
	runOnce := func(id string) {
		ws, err := e.Prepare(ctx, specFor(t, id, repo))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
			t.Fatal(err)
		}
		if out, err := e.Collect(ctx, ws); err != nil || out.State != core.RunStateSucceeded {
			t.Fatalf("Collect = %+v, %v", out, err)
		}
		if err := e.Teardown(ctx, ws.RunID); err != nil {
			t.Fatal(err)
		}
	}
	runOnce("r1")
	task := "factory-fx-task-env-t1"
	p := k.pod(task)
	if p == nil || p.annotations["factory.task"] != "env-t1" || p.labels["factory.task"] != "env-t1" {
		t.Fatalf("task pod = %+v", p)
	}
	if p.annotations["factory.idle-since"] == "" {
		t.Fatal("Teardown must mark a reused pod idle")
	}
	runOnce("r2")
	if k.countCalls("create -f -") != 1 {
		t.Fatal("second run must reuse the pod")
	}
	if n, err := e.PruneIdle(ctx, nil); err != nil || n != 0 {
		t.Fatalf("fresh idle pod pruned: %d, %v", n, err)
	}
	now = now.Add(2 * time.Hour)
	if n, err := e.PruneIdle(ctx, []string{"env-t1"}); err != nil || n != 0 || k.pod(task) == nil {
		t.Fatalf("kept task pruned: %d, %v", n, err)
	}
	if n, err := e.PruneIdle(ctx, nil); err != nil || n != 1 || k.pod(task) != nil {
		t.Fatalf("PruneIdle = %d, %v", n, err)
	}
	runOnce("r3")
	if err := e.ReleaseTask(ctx, "env-t1"); err != nil || k.pod(task) != nil {
		t.Fatalf("ReleaseTask: %v", err)
	}
}

func TestContainerExecutorScripts(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	e := newExec(t, kubekit.PodConfig{}, k)
	repo := core.RepoSpec{Name: "app", URL: "u", Write: true}
	ws, _ := e.Prepare(ctx, specFor(t, "r", repo))
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	k.shellOut = func(_, script string) (string, error) {
		switch {
		case strings.Contains(script, "rev-list --count"):
			return "2", nil
		case strings.Contains(script, "push origin"):
			return "pushed\nabc123", nil
		}
		return "deadbeef", nil
	}
	if sha, err := e.HeadSHA(ctx, ws); err != nil || sha != "deadbeef" {
		t.Fatalf("HeadSHA = %q, %v", sha, err)
	}
	if un, err := e.HasUnpushedCommits(ctx, ws); err != nil || !un {
		t.Fatalf("HasUnpushedCommits = %v, %v", un, err)
	}
	if err := e.VerifyHygiene(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if sha, err := e.PushBranch(ctx, ws, "b"); err != nil || sha != "abc123" {
		t.Fatalf("PushBranch = %q, %v", sha, err)
	}
	if _, err := e.PushBranch(ctx, ws, ""); err == nil {
		t.Fatal("empty branch must fail")
	}
}

func TestPrepareRefusesNetworkPoliciesWithoutEnforcement(t *testing.T) {
	e := newExec(t, kubekit.PodConfig{}, newFakeKube(t))
	sp := specFor(t, "r")
	sp.Environment.Network = core.NetworkPolicy{Mode: "none"}
	if _, err := e.Prepare(context.Background(), sp); err == nil || !strings.Contains(err.Error(), "network_enforced") {
		t.Fatalf("err = %v", err)
	}
	if e.Caps().NetworkPolicy {
		t.Fatal("Caps.NetworkPolicy without network_enforced")
	}
	if !newExec(t, kubekit.PodConfig{NetworkEnforced: true}, newFakeKube(t)).Caps().NetworkPolicy {
		t.Fatal("Caps.NetworkPolicy with network_enforced")
	}
}

func TestPodManifestMountsTheDefinitionOnlyInsideTheOrchestrator(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{"factory.yaml": "name: fx\n", "roles/dev.md": "# dev\n"} {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	e := newExec(t, kubekit.PodConfig{}, newFakeKube(t))
	e.definitionDir = dir
	entry := common.Entry{Spec: specFor(t, "r1")}

	inCluster := func(string) string { return "factory" }
	e.getenv = inCluster
	volumes, mounts := renderedVolumes(t, e, entry)
	if got := volumes["definition"]; got == nil {
		t.Fatalf("no definition volume: %v", volumes)
	} else if cm, _ := got["configMap"].(map[string]any); cm["name"] != "factory-fx-definition" || len(cm["items"].([]any)) != 2 {
		t.Errorf("configMap = %v", cm)
	}
	if m := mounts["definition"]; m == nil || m["mountPath"] != kubekit.DefinitionDir || m["readOnly"] != true {
		t.Errorf("mount = %v", m)
	}

	e.cfg.Namespace = "factory" // a dedicated namespace is fine when it is the orchestrator's own
	if _, mounts = renderedVolumes(t, e, entry); mounts["definition"] == nil {
		t.Error("no definition mount in the orchestrator's own namespace")
	}

	other := newExec(t, kubekit.PodConfig{Namespace: "elsewhere"}, newFakeKube(t))
	other.definitionDir, other.getenv = dir, inCluster
	if volumes, mounts = renderedVolumes(t, other, entry); volumes["definition"] != nil || mounts["definition"] != nil {
		t.Errorf("definition mount in another namespace: %v %v", volumes, mounts)
	}

	e.getenv = func(string) string { return "" }
	volumes, mounts = renderedVolumes(t, e, entry)
	if volumes["definition"] != nil || mounts["definition"] != nil {
		t.Errorf("definition mount outside the orchestrator: %v %v", volumes, mounts)
	}
}

func renderedVolumes(t *testing.T, e *Executor, entry common.Entry) (volumes, mounts map[string]map[string]any) {
	t.Helper()
	raw, err := e.podManifest("pod-1", entry, "r1")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	spec := m["spec"].(map[string]any)
	volumes, mounts = map[string]map[string]any{}, map[string]map[string]any{}
	for _, v := range spec["volumes"].([]any) {
		vv := v.(map[string]any)
		volumes[vv["name"].(string)] = vv
	}
	for _, c := range spec["containers"].([]any) {
		cc := c.(map[string]any)
		if cc["name"] != "agent" {
			continue
		}
		for _, mt := range cc["volumeMounts"].([]any) {
			mm := mt.(map[string]any)
			mounts[mm["name"].(string)] = mm
		}
	}
	return volumes, mounts
}

func TestListReturnsRunIDs(t *testing.T) {
	k := newFakeKube(t)
	e := newExec(t, kubekit.PodConfig{}, k)
	if _, err := e.Prepare(context.Background(), specFor(t, "a")); err != nil {
		t.Fatal(err)
	}
	ids, err := e.List(context.Background())
	if err != nil || len(ids) != 1 || ids[0] != "a" {
		t.Fatalf("List = %v, %v", ids, err)
	}
	if c := k.callStrings(); !strings.Contains(c[len(c)-1], "get pods -l factory.name=fx -o jsonpath=") {
		t.Fatalf("list call %q", c[len(c)-1])
	}
}

// scriptLog answers every script the executor runs in a pod and keeps them, in order.
type scriptLog struct {
	mu      sync.Mutex
	scripts []string
}

func (l *scriptLog) run(_, script string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.scripts = append(l.scripts, script)
	return "", nil
}

func (l *scriptLog) find(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, s := range l.scripts {
		if strings.Contains(s, sub) {
			return i
		}
	}
	return -1
}

// A pod with no factory_image has no engine binary, and one outside the orchestrator's namespace
// has no definition. Setup cannot run in either, so the run skips the install, still checks the
// agent CLI, and reaches the agent instead of failing on a shell error.
func TestPreflightSkipsSetupWithoutEngineOrDefinition(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		cfg  kubekit.PodConfig
		env  func(string) string
		skip string
	}{
		"no engine binary": {kubekit.PodConfig{}, func(string) string { return "factory" }, "factory_image"},
		"no definition":    {kubekit.PodConfig{FactoryImage: "factory:1"}, func(string) string { return "" }, "namespace"},
	} {
		t.Run(name, func(t *testing.T) {
			k := newFakeKube(t)
			shell := &scriptLog{}
			k.shellOut = shell.run
			e := newExec(t, tc.cfg, k)
			e.getenv = tc.env
			e.definitionDir = t.TempDir()
			if err := os.WriteFile(filepath.Join(e.definitionDir, "factory.yaml"), []byte("name: fx\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			ws, err := e.Prepare(ctx, specFor(t, "r"))
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			cmd := runtimekit.AgentCmd{Binary: "claude"}
			if _, err := e.Start(ctx, ws, cmd); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if n := shell.find("setup"); n >= 0 {
				t.Fatalf("a pod with no %s ran setup: %s", tc.skip, shell.scripts[n])
			}
			if n := shell.find("command -v 'claude'"); n < 0 {
				t.Fatalf("the run skipped the agent CLI check too: %q", shell.scripts)
			}
		})
	}
}

// The install precedes the NetworkPolicy: an allowlist run needs egress to download its tools.
func TestPreflightRunsBeforeTheNetworkPolicy(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	shell := &scriptLog{}
	k.shellOut = shell.run
	e := newExec(t, kubekit.PodConfig{FactoryImage: "factory:1", NetworkEnforced: true,
		Config: common.Config{Network: core.NetworkPolicy{Mode: "none"}}}, k)
	e.getenv = func(string) string { return "factory" }
	e.definitionDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(e.definitionDir, "factory.yaml"), []byte("name: fx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := e.Prepare(ctx, specFor(t, "r"))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "claude"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if n := shell.find("setup"); n < 0 {
		t.Fatalf("no setup script in the pod: %q", shell.scripts)
	}
	policy := -1
	for i, c := range k.callStrings() {
		if strings.Contains(c, "apply") {
			policy = i
		}
	}
	if policy < 0 {
		t.Fatalf("no policy applied: %q", k.callStrings())
	}
	// the scripts run through kubectl exec, so their position in the call log is the order
	setupCall := -1
	for i, c := range k.callStrings() {
		if strings.Contains(c, "setup") {
			setupCall = i
		}
	}
	if setupCall < 0 || setupCall > policy {
		t.Fatalf("setup call %d, policy call %d: the install must precede the policy", setupCall, policy)
	}
}

// A pod without factory_image has no engine binary, so the tools install stays off; the environment
// setup script needs only the definition, so it must still run there and fail the run when the pod
// sees no definition at all.
func TestSetupScriptNeedsTheDefinitionNotTheEngineBinary(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "factory")
	c := newExec(t, kubekit.PodConfig{}, &fakeKube{}).newContainers()
	var spec runtimekit.WorkspaceSpec
	if c.SetupAvailable(spec) {
		t.Error("no factory_image, so the tools install must stay off")
	}
	if !c.DefinitionAvailable(spec) {
		t.Error("the definition is mounted, so the environment setup script must run")
	}
	t.Setenv("POD_NAMESPACE", "")
	if c.DefinitionAvailable(spec) {
		t.Error("a pod outside the orchestrator's namespace sees no definition, so the setup script cannot run")
	}
}

// An orchestrator that crashed leaves its agent in the task's pod, and the next one does not know the run.
func TestStopTaskEndsTheAgentOfACrashedOrchestrator(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	k.isLong = func(string) bool { return true }
	cfg := kubekit.PodConfig{Config: common.Config{Checkout: "container", Reuse: true}}
	crashed := newExec(t, cfg, k)
	ws, err := crashed.Prepare(ctx, specFor(t, "r1", core.RepoSpec{Name: "app", URL: "u", Write: true}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crashed.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	p := k.pod("factory-fx-task-env-t1")
	next := newExec(t, cfg, k)
	if err := next.Stop(ctx, "r1"); err != nil || p.finished {
		t.Fatalf("Stop: %v, finished %v: a forgotten run has no pod", err, p.finished)
	}
	if err := next.StopTask(ctx, "env-t1"); err != nil || !p.finished {
		t.Fatalf("StopTask: %v, finished %v, want the agent stopped", err, p.finished)
	}
}
