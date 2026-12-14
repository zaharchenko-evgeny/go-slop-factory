package pod

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func decodePolicy(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestNetPolicyNoneDeniesEverything(t *testing.T) {
	raw, err := netPolicy("p", "fx", "demo", labelRun, "r1", core.NetworkPolicy{Mode: "none"})
	if err != nil {
		t.Fatal(err)
	}
	spec := decodePolicy(t, raw)["spec"].(map[string]any)
	if _, has := spec["egress"]; has || spec["ingress"] != nil {
		t.Fatalf("none must have no allow rules: %v", spec)
	}
	if !reflect.DeepEqual(spec["policyTypes"], []any{"Ingress", "Egress"}) {
		t.Fatalf("policyTypes = %v", spec["policyTypes"])
	}
	if sel := spec["podSelector"].(map[string]any)["matchLabels"]; !reflect.DeepEqual(sel, map[string]any{"factory.run": "r1"}) {
		t.Fatalf("selector = %v", sel)
	}
}

func TestNetPolicyAllowlistRules(t *testing.T) {
	raw, err := netPolicy("p", "fx", "demo", labelTask, "t1", core.NetworkPolicy{Mode: "allowlist",
		Allow: []string{"10.0.0.0/8", "192.0.2.7:443", "[2001:db8::/32]:8443", "2001:db8:1::/48", allowKubeDNS}})
	if err != nil {
		t.Fatal(err)
	}
	eg := decodePolicy(t, raw)["spec"].(map[string]any)["egress"].([]any)
	if len(eg) != 5 {
		t.Fatalf("egress = %v", eg)
	}
	cidr := func(i int) string {
		return eg[i].(map[string]any)["to"].([]any)[0].(map[string]any)["ipBlock"].(map[string]any)["cidr"].(string)
	}
	if cidr(0) != "10.0.0.0/8" || cidr(1) != "192.0.2.7/32" || cidr(2) != "2001:db8::/32" || cidr(3) != "2001:db8:1::/48" {
		t.Fatalf("cidrs = %s %s %s %s", cidr(0), cidr(1), cidr(2), cidr(3))
	}
	if eg[0].(map[string]any)["ports"] != nil {
		t.Fatal("entry without port must allow every port")
	}
	if p := eg[1].(map[string]any)["ports"].([]any)[0].(map[string]any); p["port"] != float64(443) || p["protocol"] != "TCP" {
		t.Fatalf("port = %v", p)
	}
	dns := eg[4].(map[string]any)
	if !strings.Contains(string(raw), `"k8s-app":"kube-dns"`) || len(dns["ports"].([]any)) != 2 {
		t.Fatalf("dns rule = %v", dns)
	}
}

func TestAllowlistWithoutDNSEntryHasNoDNS(t *testing.T) {
	raw, _ := netPolicy("p", "fx", "demo", labelRun, "r", core.NetworkPolicy{Mode: "allowlist", Allow: []string{"10.0.0.0/8"}})
	if strings.Contains(string(raw), "kube-dns") || strings.Contains(string(raw), "53") {
		t.Fatalf("DNS allowed without being asked: %s", raw)
	}
}

func netExec(t *testing.T, k *fakeKube, cc common.Config) *Executor {
	return newExec(t, kubekit.PodConfig{Config: cc, NetworkEnforced: true}, k)
}

func startNet(t *testing.T, e *Executor, sp runtimekit.WorkspaceSpec) runtimekit.Workspace {
	t.Helper()
	ctx := context.Background()
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "x"}); err != nil {
		t.Fatal(err)
	}
	return ws
}

func indexOf(calls []string, sub string) int {
	for i, c := range calls {
		if strings.Contains(c, sub) {
			return i
		}
	}
	return -1
}

func TestPolicyAppliedAfterCheckoutBeforeAgentAndDeletedAtTeardown(t *testing.T) {
	k := newFakeKube(t)
	e := netExec(t, k, common.Config{Network: core.NetworkPolicy{Mode: "none"}})
	ws := startNet(t, e, specFor(t, "r1", core.RepoSpec{Name: "app", URL: "u", Write: true}))
	calls := k.callStrings()
	prep, apply, launch := indexOf(calls, "git clone"), indexOf(calls, "apply -f -"), indexOf(calls, "#op:launch")
	if prep < 0 || apply < 0 || launch < 0 || !(prep < apply && apply < launch) {
		t.Fatalf("order prepare=%d apply=%d launch=%d in %v", prep, apply, launch, calls)
	}
	if k.policies["factory-fx-r1"] == nil {
		t.Fatalf("policies = %v", k.policies)
	}
	if _, err := e.Collect(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	if err := e.Teardown(context.Background(), ws.RunID); err != nil {
		t.Fatal(err)
	}
	if len(k.policies) != 0 || k.countCalls("delete networkpolicy factory-fx-r1 --ignore-not-found") != 1 {
		t.Fatalf("policy left: %v", k.policies)
	}
}

func TestEnvironmentNetworkWinsAndOpenAppliesNothing(t *testing.T) {
	k := newFakeKube(t)
	e := netExec(t, k, common.Config{Network: core.NetworkPolicy{Mode: "none"}})
	sp := specFor(t, "r1")
	sp.Environment.Network = core.NetworkPolicy{Mode: "open"}
	startNet(t, e, sp)
	if k.countCalls("apply -f -") != 0 {
		t.Fatal("environment open must win over executor none")
	}
	sp2 := specFor(t, "r2")
	sp2.Environment.Network = core.NetworkPolicy{Mode: "allowlist", Allow: []string{"10.0.0.0/8"}}
	startNet(t, e, sp2)
	if k.policies["factory-fx-r2"] == nil {
		t.Fatal("environment allowlist must win over executor none")
	}
}

func TestReusedPodPolicySelectsTaskAndIsDeletedAtRelease(t *testing.T) {
	k := newFakeKube(t)
	e := netExec(t, k, common.Config{Checkout: "container", Reuse: true, Network: core.NetworkPolicy{Mode: "none"}})
	repo := core.RepoSpec{Name: "app", URL: "u", Write: true}
	ws := startNet(t, e, specFor(t, "r1", repo))
	if _, err := e.Collect(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	if err := e.Teardown(context.Background(), ws.RunID); err != nil {
		t.Fatal(err)
	}
	task := "factory-fx-task-env-t1"
	sel := k.policies[task]["spec"].(map[string]any)["podSelector"].(map[string]any)["matchLabels"]
	if !reflect.DeepEqual(sel, map[string]any{"factory.task": "env-t1"}) {
		t.Fatalf("selector = %v (policies %v)", sel, k.policies)
	}
	// a second run re-clones: the old policy must be gone before the checkout, back after it
	startNet(t, e, specFor(t, "r2", repo))
	calls := k.callStrings()
	del, prep, apply := lastIndex(calls, "delete networkpolicy"), lastIndex(calls, "git clone"), lastIndex(calls, "apply -f -")
	if !(del < prep && prep < apply) {
		t.Fatalf("reused pod: delete=%d prepare=%d apply=%d", del, prep, apply)
	}
	if err := e.ReleaseTask(context.Background(), "env-t1"); err != nil || len(k.policies) != 0 {
		t.Fatalf("ReleaseTask: %v, policies %v", err, k.policies)
	}
}

func lastIndex(calls []string, sub string) int {
	for i := len(calls) - 1; i >= 0; i-- {
		if strings.Contains(calls[i], sub) {
			return i
		}
	}
	return -1
}

func TestPrepareRefusesHostAllowEntry(t *testing.T) {
	e := netExec(t, newFakeKube(t), common.Config{})
	sp := specFor(t, "r")
	sp.Environment.Network = core.NetworkPolicy{Mode: "allowlist", Allow: []string{"github.com"}}
	if _, err := e.Prepare(context.Background(), sp); err == nil || !strings.Contains(err.Error(), "Cilium") {
		t.Fatalf("err = %v", err)
	}
}

const envTemplate = `apiVersion: v1
kind: Pod
spec:
  containers:
    - name: agent
      image: env-image
`

func TestEnvironmentPodTemplateReplacesExecutorTemplate(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "env.yaml"), []byte(envTemplate), 0o644); err != nil {
		t.Fatal(err)
	}
	k := newFakeKube(t)
	e := newExec(t, kubekit.PodConfig{Image: "exec-image"}, k)
	e.baseDir = dir
	sp := specFor(t, "r1")
	sp.Environment.Config = map[string]any{"pod": map[string]any{"template": "env.yaml"}}
	startNet(t, e, sp)
	img := func(name string) string {
		c := k.pod(name).manifest["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
		return c["image"].(string)
	}
	// the executor-level Image overrides a template image, as for pod_template
	if got := img("factory-fx-r1"); got != "exec-image" {
		t.Fatalf("image = %q", got)
	}
	e2 := newExec(t, kubekit.PodConfig{}, k)
	e2.baseDir = dir
	startNet(t, e2, specFor(t, "r2")) // no template and no image anywhere: Prepare would fail
}

func TestEnvironmentPodTemplateRefusesOwnedFields(t *testing.T) {
	dir := t.TempDir()
	bad := strings.Replace(envTemplate, "image: env-image", "image: i\n      command: [x]", 1)
	if err := os.WriteFile(filepath.Join(dir, "bad.yaml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newExec(t, kubekit.PodConfig{}, newFakeKube(t))
	e.baseDir = dir
	sp := specFor(t, "r1")
	sp.EnvironmentName = "dev"
	sp.Environment.Config = map[string]any{"pod": map[string]any{"template": "bad.yaml"}}
	if _, err := e.Prepare(context.Background(), sp); err == nil || !strings.Contains(err.Error(), "owned by the executor") || !strings.Contains(err.Error(), "dev") {
		t.Fatalf("err = %v", err)
	}
	sp.Environment.Config = map[string]any{"pod": map[string]any{"template": "missing.yaml"}}
	if _, err := e.Prepare(context.Background(), sp); err == nil {
		t.Fatal("missing template must fail")
	}
}

func TestNetPolicyIsLabelledWithTheFactory(t *testing.T) {
	raw, err := netPolicy("p", "fx", "demo", labelRun, "r1", core.NetworkPolicy{Mode: "none"})
	if err != nil {
		t.Fatal(err)
	}
	got := decodePolicy(t, raw)["metadata"].(map[string]any)["labels"]
	want := map[string]any{"factory.name": "fx", "app.kubernetes.io/part-of": "demo", "app.kubernetes.io/managed-by": "go-slop-factory"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("labels = %v", got)
	}
}
