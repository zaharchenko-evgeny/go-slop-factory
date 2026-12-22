package pod

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestRenderOverlaysResourcesOntoTemplate(t *testing.T) {
	tmpl := `
apiVersion: v1
kind: Pod
spec:
  containers:
    - name: agent
      image: img:1
      resources:
        requests: {cpu: "500m", nvidia.com/gpu: "1"}
        limits:   {memory: "2Gi", nvidia.com/gpu: "1"}
    - name: sidecar
      image: side:1
      resources: {limits: {cpu: "200m"}}
`
	m := render(t, tmpl, kubekit.PodConfig{Config: common.Config{Checkout: "container"}}, PodInput{
		Name: "p1",
		Resources: &kubekit.ContainerResources{
			Requests: map[string]string{"cpu": "4", "memory": "16Gi", "ephemeral-storage": "40Gi"},
			Limits:   map[string]string{"cpu": "8", "memory": "16Gi"},
		},
	})
	spec := m["spec"].(map[string]any)
	agent := containerNamed(spec, "agent")
	want := map[string]any{
		"requests": map[string]any{"cpu": "4", "memory": "16Gi", "ephemeral-storage": "40Gi", "nvidia.com/gpu": "1"},
		"limits":   map[string]any{"cpu": "8", "memory": "16Gi", "nvidia.com/gpu": "1"},
	}
	if !reflect.DeepEqual(agent["resources"], want) {
		t.Fatalf("agent resources = %#v, want %#v", agent["resources"], want)
	}
	sidecar := containerNamed(spec, "sidecar")
	if sidecar["resources"].(map[string]any)["limits"].(map[string]any)["cpu"] != "200m" {
		t.Fatalf("sidecar resources changed: %#v", sidecar["resources"])
	}
}

func TestPodManifestUsesProfileThenExecutorResources(t *testing.T) {
	e, err := NewWithRunner("agents", kubekit.PodConfig{
		Image:     "img:1",
		Resources: &kubekit.ContainerResources{Requests: map[string]string{"cpu": "1", "memory": "2Gi"}},
	}, nil, func(_ context.Context, _ kubekit.Call) (kubekit.Result, error) { return kubekit.Result{}, nil })
	if err != nil {
		t.Fatal(err)
	}
	e.definitionDir = ""

	// 1. Profile with pod binding overrides executor default
	rp := runtimekit.ResourceProfile{Bindings: map[string]any{
		"pod": map[string]any{
			"requests": map[string]any{"cpu": "4", "memory": "16Gi"},
			"limits":   map[string]any{"cpu": "8", "memory": "16Gi"},
		},
	}}
	entry := common.Entry{Spec: runtimekit.WorkspaceSpec{
		EnvironmentName: "heavy",
		Resolved:        &runtimekit.Resolved{Resources: &rp},
	}}
	raw, err := e.podManifest("p-heavy", entry, "r1")
	if err != nil {
		t.Fatal(err)
	}
	var podObj map[string]any
	if err := json.Unmarshal(raw, &podObj); err != nil {
		t.Fatal(err)
	}
	res := containerNamed(podObj["spec"].(map[string]any), "agent")["resources"].(map[string]any)
	if res["requests"].(map[string]any)["cpu"] != "4" || res["limits"].(map[string]any)["cpu"] != "8" {
		t.Fatalf("heavy pod resources = %#v", res)
	}

	// 2. Profile with no pod binding falls back to executor default
	airOnly := runtimekit.ResourceProfile{Bindings: map[string]any{"air": "small"}}
	entry.Spec.Resolved = &runtimekit.Resolved{Resources: &airOnly}
	raw, err = e.podManifest("p-default", entry, "r2")
	if err != nil {
		t.Fatal(err)
	}
	podObj = nil
	if err := json.Unmarshal(raw, &podObj); err != nil {
		t.Fatal(err)
	}
	res = containerNamed(podObj["spec"].(map[string]any), "agent")["resources"].(map[string]any)
	if res["requests"].(map[string]any)["cpu"] != "1" || res["requests"].(map[string]any)["memory"] != "2Gi" {
		t.Fatalf("default pod resources = %#v", res)
	}
}

func TestValidatePodChecksProfileAndExecutorResources(t *testing.T) {
	fc := runtimekit.Set(core.FactoryConfig{Name: "fx"}, runtimekit.Declared{
		Resources: map[string]runtimekit.ResourceProfile{
			"bad": {Bindings: map[string]any{
				"pod": map[string]any{"requests": map[string]any{"cpu": "4"}, "limits": map[string]any{"cpu": "2"}},
			}},
		},
		Executors: map[string]runtimekit.ExecutorConfig{
			"agents": {Type: Type, Config: map[string]any{
				"image":     "img:1",
				"resources": map[string]any{"requests": map[string]any{"memory": "nope"}},
			}},
		},
	})
	cw := &core.CompiledWorkflow{Definition: core.Definition{Factory: fc}}
	errs := validatePod(cw, nil, "")
	joined := ""
	for _, err := range errs {
		joined += err.Error() + "\n"
	}
	for _, want := range []string{"resources.bad", "exceeds limit", `executor "agents" resources`, "invalid Kubernetes quantity"} {
		if !strings.Contains(joined, want) {
			t.Errorf("errs = %q, want %q", joined, want)
		}
	}
}
