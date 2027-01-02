package kubernetes_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/agents"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/sqlite"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/surfaces/kubernetes"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const factoryYAML = `name: demo
surface: cluster
trackers:
  main: {adapter: sqlite, path: /var/lib/factory/demo/tasks.sqlite}
defaults: {harness: command}
roles:
  worker: {prompt: roles/worker.md}
agents:
  worker:
    role: worker
    harness: command
    settings: {binary: /bin/sh, args: [-c, "true"]}
environments:
  main: {tracker: main}
executors:
  agents: {type: pod, image: alpine/git}
surfaces:
  cluster:
    type: kubernetes
    context: kind-test
    namespace: factory
    image: factory:dev
    executor: agents
    manifests: [k8s]
`

const workflowYAML = `stages:
  final: [done]
  working:
    work: {node: do, timeout: 30m}
nodes:
  do:
    agent: worker
    environment: main
    on: [stage.changed]
    when: 'task.stage == "work"'
    outcomes:
      done: {do: [{stage.set: done}]}
`

type fakeKube struct {
	mu    sync.Mutex
	calls []string
	stdin []string // stdin[i] is what calls[i] read
	// reply returns stdout, exit code and error for a call line (after the context and namespace flags).
	reply func(line, stdin string) (string, int, error)
}

func (f *fakeKube) run(_ context.Context, c kubekit.Call) (kubekit.Result, error) {
	args := c.Args
	if len(args) >= 2 && args[0] == "--context" {
		args = args[2:]
	}
	if len(args) >= 2 && args[0] == "-n" {
		args = args[2:]
	}
	line := strings.Join(args, " ")
	var in string
	if c.Stdin != nil {
		b, _ := readAll(c.Stdin)
		in = string(b)
	}
	f.mu.Lock()
	f.calls = append(f.calls, line)
	f.stdin = append(f.stdin, in)
	f.mu.Unlock()
	out, code, err := f.reply(line, in)
	return kubekit.Result{Stdout: out, Code: code}, err
}

func readAll(r interface{ Read([]byte) (int, error) }) ([]byte, error) {
	var out []byte
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		out = append(out, buf[:n]...)
		if err != nil {
			return out, nil
		}
	}
}

func (f *fakeKube) called(prefix string) bool {
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func newSurface(t *testing.T, kube *fakeKube, env map[string]string) (*kubernetes.Surface, core.Definition) {
	t.Helper()
	return newSurfaceFrom(t, factoryYAML, kube, env)
}

func newSurfaceFrom(t *testing.T, factory string, kube *fakeKube, env map[string]string) (*kubernetes.Surface, core.Definition) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{"factory.yaml": factory, "workflow.yaml": workflowYAML, "roles/worker.md": "# worker\n", "k8s/kustomization.yaml": "resources: []\n"} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{trackerkit.Plugin(), triggerkit.Plugin(), vcs.Plugin(), runtimekit.Plugin(), agents.Plugin(), executors.Plugin(), sqlite.Plugin(), observerkit.Plugin(), kubernetes.Plugin()} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := kubernetes.NewWithRunner("cluster", def.Factory.Surfaces["cluster"], reg, kube.run, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return s, def
}

func notFound() error { return errors.New("Error from server (NotFound): not found") }

// cluster is a minimal fake of what the surface reads: an optional StatefulSet and namespace.
func cluster(sts string) func(string, string) (string, int, error) {
	return func(line, _ string) (string, int, error) {
		switch {
		case strings.HasPrefix(line, "get namespace"):
			return "namespace/factory", 0, nil
		case strings.HasPrefix(line, "get statefulset factory-demo -o jsonpath"):
			if sts == "" {
				return "", 1, notFound()
			}
			return sts, 0, nil
		case strings.HasPrefix(line, "get serviceaccount,role"):
			if sts == "" {
				return "", 0, nil
			}
			return "ServiceAccount/factory-demo\nStatefulSet/factory-demo\n", 0, nil
		case strings.HasPrefix(line, "diff "):
			return "", 0, nil
		case strings.HasPrefix(line, "kustomize"):
			return "", 0, nil
		case strings.HasPrefix(line, "label --local"):
			return "apiVersion: v1\nkind: List\nitems: []\n", 0, nil
		case strings.HasPrefix(line, "api-resources"):
			return "pods\nconfigmaps\npersistentvolumeclaims\nevents\nstatefulsets.apps\n", 0, nil
		}
		return "", 0, nil
	}
}

func TestStartForegroundRefusedOutsideItsPod(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"laptop":         {},
		"another pod":    {"POD_NAME": "other-0", "POD_NAMESPACE": "factory"},
		"second ordinal": {"POD_NAME": "factory-demo-1", "POD_NAMESPACE": "factory"},
		"wrong ns":       {"POD_NAME": "factory-demo-0", "POD_NAMESPACE": "elsewhere"},
	} {
		t.Run(name, func(t *testing.T) {
			kube := &fakeKube{reply: cluster("1")}
			s, def := newSurface(t, kube, env)
			err := s.Start(context.Background(), def, core.StartOpts{Foreground: true})
			if err == nil || !strings.Contains(err.Error(), "only inside its own pod") {
				t.Fatalf("err = %v", err)
			}
			if len(kube.calls) != 0 {
				t.Fatalf("a refused start must not touch the cluster: %v", kube.calls)
			}
		})
	}
}

func TestKitMethodsRefusedOutsideThePod(t *testing.T) {
	kube := &fakeKube{reply: cluster("1")}
	s, def := newSurface(t, kube, nil)
	ctx := context.Background()
	if _, err := s.Submit(ctx, def, core.Delivery{}); err == nil || !strings.Contains(err.Error(), "forwards it there") {
		t.Fatalf("submit err = %v", err)
	}
	if _, err := s.RunTask(ctx, def, core.TaskRef{}, core.RunOpts{}); err == nil {
		t.Fatal("run must be refused")
	}
	if _, err := s.Halt(ctx, def, core.HaltState{}); err == nil {
		t.Fatal("halt must be refused")
	}
	if err := s.Resume(ctx, def); err == nil {
		t.Fatal("resume must be refused")
	}
	if _, err := s.FollowupTask(ctx, def, core.TaskRef{}, runtimekit.FollowupOpts{}); err == nil {
		t.Fatal("followup must be refused")
	}
	if _, err := s.ExecTask(ctx, def, core.TaskRef{}, runtimekit.ExecOpts{}); err == nil {
		t.Fatal("exec must be refused")
	}
	if hs, err := s.ReadHalt(ctx, def); err != nil || hs.Halted {
		t.Fatalf("read halt = %+v, %v", hs, err)
	}
	if len(kube.calls) != 0 {
		t.Fatalf("a refused call must not touch the cluster: %v", kube.calls)
	}
}

// podReady answers the readiness probe of Forward and records the exec line it streams.
func podReady(ready string, execCode int, execOut string) func(string, string) (string, int, error) {
	base := cluster("1")
	return func(line, in string) (string, int, error) {
		switch {
		case strings.HasPrefix(line, "get pod factory-demo-0"):
			if ready == "notfound" {
				return "", 1, notFound()
			}
			return ready, 0, nil
		case strings.HasPrefix(line, "exec "):
			if execCode != 0 {
				return execOut, execCode, errors.New("exit status")
			}
			return execOut, 0, nil
		}
		return base(line, in)
	}
}

func TestForwardBuildsTheExecLine(t *testing.T) {
	for name, tc := range map[string]struct {
		tty  bool
		want string
	}{
		"plain": {false, "exec -i factory-demo-0 -c factory -- factory -C /etc/factory/definition --surface cluster --json task show T-1"},
		"tty":   {true, "exec -i -t factory-demo-0 -c factory -- factory -C /etc/factory/definition --surface cluster --json task show T-1"},
	} {
		t.Run(name, func(t *testing.T) {
			kube := &fakeKube{reply: podReady("true", 0, "")}
			s, def := newSurface(t, kube, nil)
			exit, forwarded, err := s.Forward(context.Background(), def, runtimekit.ForwardRequest{
				Args: []string{"--json", "task", "show", "T-1"}, Stdin: strings.NewReader("in"), TTY: tc.tty,
			})
			if err != nil || exit != 0 || !forwarded {
				t.Fatalf("forward = %d, %v, %v", exit, forwarded, err)
			}
			last := kube.calls[len(kube.calls)-1]
			if last != tc.want {
				t.Fatalf("exec line\n got %q\nwant %q", last, tc.want)
			}
			if kube.stdin[len(kube.stdin)-1] != "in" {
				t.Fatalf("stdin = %q", kube.stdin[len(kube.stdin)-1])
			}
		})
	}
}

func TestForwardNeedsARunningPod(t *testing.T) {
	for _, ready := range []string{"", "false", "notfound"} {
		kube := &fakeKube{reply: podReady(ready, 0, "")}
		s, def := newSurface(t, kube, nil)
		_, forwarded, err := s.Forward(context.Background(), def, runtimekit.ForwardRequest{Args: []string{"tick"}})
		if err == nil || !forwarded || !strings.Contains(err.Error(), "factory --surface cluster start") {
			t.Fatalf("ready=%q: forwarded=%v err=%v", ready, forwarded, err)
		}
		if kube.called("exec ") {
			t.Fatalf("ready=%q: exec ran against a pod that is not ready", ready)
		}
	}
}

func TestForwardRunsNothingInsideItsOwnPod(t *testing.T) {
	kube := &fakeKube{reply: podReady("true", 0, "")}
	s, def := newSurface(t, kube, map[string]string{"POD_NAME": "factory-demo-0", "POD_NAMESPACE": "factory"})
	exit, forwarded, err := s.Forward(context.Background(), def, runtimekit.ForwardRequest{Args: []string{"tick"}})
	if err != nil || exit != 0 || forwarded || len(kube.calls) != 0 {
		t.Fatalf("forward = %d, %v, %v, calls %v", exit, forwarded, err, kube.calls)
	}
}

func TestLifecycleVerbsRefusedInsideThePod(t *testing.T) {
	in := map[string]string{"POD_NAME": "factory-demo-0", "POD_NAMESPACE": "factory"}
	kube := &fakeKube{reply: cluster("1")}
	s, def := newSurface(t, kube, in)
	ctx := context.Background()
	if err := s.Stop(ctx, def, false); err == nil {
		t.Error("stop inside the pod must fail")
	}
	if err := s.Start(ctx, def, core.StartOpts{}); err == nil {
		t.Error("background start inside the pod must fail")
	}
	if err := s.Remove(ctx, def, true); err == nil {
		t.Error("remove inside the pod must fail")
	}
	if len(kube.calls) != 0 {
		t.Fatalf("calls = %v", kube.calls)
	}
}

func TestPlanRendersAndDiffs(t *testing.T) {
	base := cluster("0")
	kube := &fakeKube{reply: func(line, in string) (string, int, error) {
		if strings.HasPrefix(line, "diff ") && strings.Contains(in, "kind: ConfigMap") {
			return "diff", 1, errors.New("exit status 1")
		}
		return base(line, in)
	}}
	s, def := newSurface(t, kube, nil)
	plan, err := s.Plan(context.Background(), def)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range plan.Items {
		got[it.Kind] = it.Action
	}
	// the fake cluster knows a ServiceAccount and a StatefulSet only
	want := map[string]string{"Namespace": "noop", "ServiceAccount": "noop", "Role": "create", "ConfigMap": "create", "StatefulSet": "noop", "Manifests": "noop", "Warning": "noop"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q (plan %+v)", k, got[k], v, plan.Items)
		}
	}
	if kube.called("apply") {
		t.Error("plan must not apply")
	}
}

func TestPlanMarksADifferingExistingObjectUpdate(t *testing.T) {
	base := cluster("1")
	kube := &fakeKube{reply: func(line, in string) (string, int, error) {
		if strings.HasPrefix(line, "diff ") && strings.Contains(in, "kind: StatefulSet") {
			return "diff", 1, errors.New("exit status 1")
		}
		return base(line, in)
	}}
	s, def := newSurface(t, kube, nil)
	plan, err := s.Plan(context.Background(), def)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range plan.Items {
		if it.Kind == "StatefulSet" && it.Action != "update" {
			t.Errorf("statefulset = %+v", it)
		}
	}
}

func TestPlanFailsWhenReplicasAbove1(t *testing.T) {
	s, def := newSurface(t, &fakeKube{reply: cluster("2")}, nil)
	if _, err := s.Plan(context.Background(), def); err == nil || !strings.Contains(err.Error(), "single writer") {
		t.Fatalf("err = %v", err)
	}
}

func TestApplyKeepsReplicasAndLabelsManifests(t *testing.T) {
	kube := &fakeKube{reply: cluster("1")}
	s, def := newSurface(t, kube, nil)
	if err := s.Apply(context.Background(), def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	var applies []string
	for _, c := range kube.calls {
		if strings.HasPrefix(c, "apply ") {
			applies = append(applies, c)
		}
	}
	if len(applies) != 2 {
		t.Fatalf("applies = %v (calls %v)", applies, kube.calls)
	}
	for _, a := range applies {
		if !strings.Contains(a, "--server-side") || !strings.Contains(a, "--field-manager=go-slop-factory") {
			t.Errorf("apply = %s", a)
		}
	}
	if sts := kube.stdinOf("apply "); !strings.Contains(sts, "replicas: 1") || !strings.Contains(sts, "kind: StatefulSet") {
		t.Errorf("replicas not kept: %s", sts)
	}
	if !kube.called("label --local") {
		t.Error("manifests dirs are labelled")
	}
	if kube.called("create namespace") {
		t.Error("the namespace exists")
	}
}

func TestApplyCreatesMissingNamespace(t *testing.T) {
	base := cluster("")
	kube := &fakeKube{reply: func(line, in string) (string, int, error) {
		if strings.HasPrefix(line, "get namespace") {
			return "", 1, notFound()
		}
		return base(line, in)
	}}
	s, def := newSurface(t, kube, nil)
	if err := s.Apply(context.Background(), def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	if !kube.called("create namespace factory") {
		t.Fatalf("calls = %v", kube.calls)
	}
	if !strings.Contains(kube.stdinOf("apply "), "replicas: 0") {
		t.Error("a new factory is deployed stopped")
	}
}

// stdinOf is what the first call with the prefix read.
func (f *fakeKube) stdinOf(prefix string) string {
	for i, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return f.stdin[i]
		}
	}
	return ""
}

func TestStartScalesToOneAndWaits(t *testing.T) {
	kube := &fakeKube{reply: cluster("0")}
	s, def := newSurface(t, kube, nil)
	if err := s.Start(context.Background(), def, core.StartOpts{}); err != nil {
		t.Fatal(err)
	}
	if !kube.called("scale statefulset/factory-demo --replicas=1") || !kube.called("rollout status statefulset/factory-demo") {
		t.Fatalf("calls = %v", kube.calls)
	}
	s, def = newSurface(t, &fakeKube{reply: cluster("")}, nil)
	if err := s.Start(context.Background(), def, core.StartOpts{}); err == nil || !strings.Contains(err.Error(), "factory deploy") {
		t.Fatalf("not deployed: %v", err)
	}
}

func TestStopScalesToZero(t *testing.T) {
	kube := &fakeKube{reply: cluster("1")}
	s, def := newSurface(t, kube, nil)
	if err := s.Stop(context.Background(), def, false); err != nil {
		t.Fatal(err)
	}
	if !kube.called("scale statefulset/factory-demo --replicas=0") || !kube.called("wait --for=delete pod/factory-demo-0") || kube.called("delete pod") {
		t.Fatalf("calls = %v", kube.calls)
	}
	kube = &fakeKube{reply: cluster("1")}
	s, def = newSurface(t, kube, nil)
	if err := s.Stop(context.Background(), def, true); err != nil {
		t.Fatal(err)
	}
	if !kube.called("delete pod factory-demo-0 --grace-period=0 --force") {
		t.Fatalf("now must force-delete: %v", kube.calls)
	}
	kube = &fakeKube{reply: cluster("")}
	s, def = newSurface(t, kube, nil)
	if err := s.Stop(context.Background(), def, false); err != nil || kube.called("scale") {
		t.Fatalf("an absent factory stops trivially: %v %v", err, kube.calls)
	}
}

const stsJSON = `{"spec":{"replicas":1,"template":{"metadata":{"annotations":{"go-slop-factory/definition-hash":"abc"}},"spec":{"containers":[{"name":"factory","image":"factory:dev"}]}}},"status":{"readyReplicas":1}}`

func TestStatusMergesPodStatus(t *testing.T) {
	base := cluster("1")
	kube := &fakeKube{reply: func(line, in string) (string, int, error) {
		switch {
		case strings.HasPrefix(line, "get statefulset factory-demo -o json"):
			return stsJSON, 0, nil
		case strings.HasPrefix(line, "exec factory-demo-0 -c factory --"):
			return `{"surface":"cluster","deployed":true,"running":true,"pid":1,"active_runs":2,"detail":"owner x"}`, 0, nil
		}
		return base(line, in)
	}}
	s, def := newSurface(t, kube, nil)
	st, err := s.Status(context.Background(), def)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Deployed || !st.Running || st.PID != 1 || st.ActiveRuns != 2 {
		t.Fatalf("status = %+v", st)
	}
	for _, want := range []string{"image=factory:dev", "definition=abc", "stale", "owner x"} {
		if !strings.Contains(st.Detail, want) {
			t.Errorf("detail %q lacks %q", st.Detail, want)
		}
	}
}

func TestStatusNotDeployed(t *testing.T) {
	kube := &fakeKube{reply: func(line, _ string) (string, int, error) {
		if strings.HasPrefix(line, "get statefulset") {
			return "", 1, notFound()
		}
		return "", 0, nil
	}}
	s, def := newSurface(t, kube, nil)
	st, err := s.Status(context.Background(), def)
	if err != nil || st.Deployed || st.Running || st.Detail != "not deployed" {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestRemoveDeletesByLabelAndPurgeTakesTheClaims(t *testing.T) {
	for _, purge := range []bool{false, true} {
		kube := &fakeKube{reply: cluster("1")}
		s, def := newSurface(t, kube, nil)
		if err := s.Remove(context.Background(), def, purge); err != nil {
			t.Fatal(err)
		}
		var del string
		for _, c := range kube.calls {
			if strings.HasPrefix(c, "delete pods,") {
				del = c
			}
		}
		if !strings.Contains(del, "-l app.kubernetes.io/part-of=demo,app.kubernetes.io/managed-by=go-slop-factory") {
			t.Fatalf("purge=%v delete = %q (calls %v)", purge, del, kube.calls)
		}
		if got := strings.Contains(del, "persistentvolumeclaims"); got != purge {
			t.Errorf("purge=%v: pvc in delete = %v", purge, got)
		}
		if strings.Contains(del, "events") {
			t.Errorf("events are derived objects: %s", del)
		}
		if !strings.HasPrefix(kube.calls[len(kube.calls)-2], "delete statefulset") {
			t.Errorf("the StatefulSet goes first: %v", kube.calls)
		}
	}
}

func TestNewRejectsBadBlocks(t *testing.T) {
	reg := core.NewRegistry()
	if _, err := kubernetes.New("c", core.SurfaceConfig{Type: kubernetes.Type}, nil); err == nil {
		t.Fatal("a registry is required")
	}
	if _, err := kubernetes.New("c", core.SurfaceConfig{Type: kubernetes.Type}, reg); err == nil || !strings.Contains(err.Error(), "executor is required") {
		t.Fatalf("err = %v", err)
	}
}

func TestEngineDefaultsTheOrchestratorImage(t *testing.T) {
	factory := strings.Replace(factoryYAML, "    image: factory:dev\n", "", 1)
	factory = strings.Replace(factory, "surfaces:", "engine: \"0.2.0\"\nsurfaces:", 1)
	s, def := newSurfaceFrom(t, factory, &fakeKube{reply: cluster("")}, nil)
	if _, err := s.Validate(def); err != nil {
		t.Fatalf("engine must default the image: %v", err)
	}

	none, noneDef := newSurfaceFrom(t, strings.Replace(factoryYAML, "    image: factory:dev\n", "", 1), &fakeKube{reply: cluster("")}, nil)
	if _, err := none.Validate(noneDef); err == nil || !strings.Contains(err.Error(), "image is required") {
		t.Fatalf("a surface without image or engine must fail: %v", err)
	}
}

func TestServeUIPortForwardsToTheUIContainer(t *testing.T) {
	kube := &fakeKube{reply: podReady("true", 0, "")}
	s, def := newSurface(t, kube, nil)
	var out strings.Builder
	served, err := s.ServeUI(context.Background(), def, "127.0.0.1:9000", &out)
	if err != nil || !served {
		t.Fatalf("serve = %v, %v", served, err)
	}
	if last := kube.calls[len(kube.calls)-1]; last != "port-forward --address 127.0.0.1 pod/factory-demo-0 9000:8765" {
		t.Fatalf("port-forward line = %q", last)
	}
	if !strings.Contains(out.String(), "http://127.0.0.1:9000") {
		t.Fatalf("out = %q", out.String())
	}
}

func TestServeUIServesNothingInsideItsOwnPod(t *testing.T) {
	kube := &fakeKube{reply: podReady("true", 0, "")}
	s, def := newSurface(t, kube, map[string]string{"POD_NAME": "factory-demo-0", "POD_NAMESPACE": "factory"})
	served, err := s.ServeUI(context.Background(), def, "0.0.0.0:8765", &strings.Builder{})
	if served || err != nil || len(kube.calls) != 0 {
		t.Fatalf("served = %v, err = %v, calls = %v", served, err, kube.calls)
	}
}

// inPod runs the surface as its orchestrator pod: the downward API env names the pod and
// FACTORY_STATE (set by the StatefulSet) points at a temp dir standing for the PVC.
func inPod(t *testing.T) (*kubernetes.Surface, core.Definition, string) {
	t.Helper()
	state := t.TempDir()
	t.Setenv("FACTORY_STATE", state)
	yaml := strings.Replace(factoryYAML, "/var/lib/factory/demo/tasks.sqlite", filepath.Join(state, "demo", "tasks.sqlite"), 1)
	kube := &fakeKube{reply: cluster("1")}
	s, def := newSurfaceFrom(t, yaml, kube, map[string]string{"POD_NAME": "factory-demo-0", "POD_NAMESPACE": "factory"})
	return s, def, state
}

func TestInPodUsesTheFactoryStateDir(t *testing.T) {
	s, def, state := inPod(t)
	ctx := context.Background()
	if st, err := s.Status(ctx, def); err != nil || st.Deployed || st.Detail != "not deployed" {
		t.Fatalf("status before any state = %+v, %v", st, err)
	}
	res, err := s.Submit(ctx, def, core.Delivery{Event: core.Event{Key: "k1", Kind: "reconcile"}})
	if err != nil || res.Queued {
		t.Fatalf("submit = %+v, %v", res, err)
	}
	for _, f := range []string{"owner", "journal.sqlite"} {
		if _, err := os.Stat(filepath.Join(state, "demo", f)); err != nil {
			t.Errorf("%s not under FACTORY_STATE/demo: %v", f, err)
		}
	}
	st, err := s.Status(ctx, def)
	if err != nil || !st.Deployed || !strings.HasPrefix(st.Detail, "owner ") {
		t.Fatalf("status after submit = %+v, %v", st, err)
	}
	if _, err := s.Halt(ctx, def, core.HaltState{Halted: true, Reason: "t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(state, "demo", "halt.json")); err != nil {
		t.Errorf("halt marker not in the state dir: %v", err)
	}
	if hs, err := s.ReadHalt(ctx, def); err != nil || !hs.Halted {
		t.Fatalf("read halt = %+v, %v", hs, err)
	}
}

func TestInPodRunTaskReachesTheDriver(t *testing.T) {
	s, def, state := inPod(t)
	_, err := s.RunTask(context.Background(), def, core.TaskRef{ID: "T-404"}, core.RunOpts{})
	if err == nil || strings.Contains(err.Error(), "forwards it there") {
		t.Fatalf("an unknown task must fail in the tracker, not at the in-pod guard: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "demo", "owner")); err != nil {
		t.Errorf("run did not initialise FACTORY_STATE/demo: %v", err)
	}
}

func TestValidateChecksThePodContract(t *testing.T) {
	const pod = "agents: {type: pod, image: alpine/git}"
	cases := map[string]struct{ executor, want string }{
		"plain pod":        {pod, ""},
		"namespace equals": {"agents: {type: pod, image: x, namespace: factory}", ""},
		"other type":       {"agents: {type: docker, image: x}", `has type "docker"`},
		"other namespace":  {"agents: {type: pod, image: x, namespace: other}", `namespace "other" differs`},
		"kube context":     {"agents: {type: pod, image: x, context: kind-x}", `sets context "kind-x"`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			yaml := strings.Replace(factoryYAML, pod, tc.executor, 1)
			s, def := newSurfaceFrom(t, yaml, &fakeKube{reply: cluster("")}, nil)
			_, err := s.Validate(def)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Validate = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate = %v, want %q", err, tc.want)
			}
			if _, err := s.Plan(context.Background(), def); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Plan = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestApplyShipsTheVersionOfTheDefinition(t *testing.T) {
	kube := &fakeKube{reply: cluster("")}
	s, def := newSurface(t, kube, nil)
	kittest.Git(t, def.Dir, "init", "-q")
	kittest.Git(t, def.Dir, "add", "-A")
	kittest.Git(t, def.Dir, "commit", "-q", "-m", "one")
	head := strings.TrimSpace(kittest.Git(t, def.Dir, "rev-parse", "--short=12", "HEAD"))
	plan, err := s.Plan(context.Background(), def)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(context.Background(), def, plan); err != nil {
		t.Fatal(err)
	}
	if applied := strings.Join(kube.stdin, "\n"); !strings.Contains(applied, core.VersionFile) || !strings.Contains(applied, head) {
		t.Fatalf("the applied manifests do not name version %s", head)
	}
}
