package pod

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func toolSpecFor(t *testing.T, env string) runtimekit.WorkspaceSpec {
	spec := specFor(t, "r1")
	spec.EnvironmentName = env
	spec.Tools = []runtimekit.Tool{{Name: "gh", Spec: runtimekit.ToolSpec{Config: map[string]any{"npm": []any{"gh@1"}}}}}
	return spec
}

// definitionWithImages is a mounted definition ConfigMap that holds images.
func definitionWithImages(t *testing.T, images map[string]string) string {
	dir := t.TempDir()
	data := map[string]string{}
	if _, err := kubekit.AddImages(data, nil, images); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"factory.yaml": "name: fx\n"}
	if v, ok := data[kubekit.ImagesKey]; ok {
		files[kubekit.ImagesKey] = v
	}
	for p, body := range files {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func agentImage(t *testing.T, raw []byte) string {
	var m struct {
		Spec struct {
			Containers []struct{ Name, Image string } `json:"containers"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, c := range m.Spec.Containers {
		if c.Name == "agent" {
			return c.Image
		}
	}
	t.Fatal("no agent container")
	return ""
}

func TestPodRunsTheToolImageDeployWroteForItsEnvironment(t *testing.T) {
	e := newExec(t, Config{Registry: "reg.example/team/"}, newFakeKube(t))
	e.getenv = func(string) string { return "factory" }
	e.definitionDir = definitionWithImages(t, map[string]string{"main": "reg.example/team/factory-fx-main:abc"})
	entry := common.Entry{Spec: toolSpecFor(t, "main")}
	raw, err := e.podManifest("pod-1", entry, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if got := agentImage(t, raw); got != "reg.example/team/factory-fx-main:abc" {
		t.Errorf("agent image = %q", got)
	}
	if volumes, mounts := renderedVolumes(t, e, entry); volumes[toolsVolume] != nil || mounts[toolsVolume] != nil {
		t.Errorf("the tools emptyDir hides the tools the image carries: %v", volumes[toolsVolume])
	}
}

func TestPodWithoutADeployedToolImageAsksForFactoryDeploy(t *testing.T) {
	e := newExec(t, Config{Registry: "reg.example"}, newFakeKube(t))
	e.getenv = func(string) string { return "factory" }
	e.definitionDir = definitionWithImages(t, map[string]string{"other": "reg.example/factory-fx-other:1"})
	_, err := e.podManifest("pod-1", common.Entry{Spec: toolSpecFor(t, "main")}, "r1")
	if err == nil || !strings.Contains(err.Error(), "run factory deploy") || !strings.Contains(err.Error(), `"main"`) {
		t.Fatalf("err = %v", err)
	}
}

// A local surface has no definition ConfigMap and no deploy step, so the pod keeps the base image
// and the tools emptyDir, and the preflight still checks the agent CLI.
func TestPodOnALocalSurfaceKeepsTheBaseImageAndPreflight(t *testing.T) {
	k := newFakeKube(t)
	shell := &scriptLog{}
	k.shellOut = shell.run
	e := newExec(t, Config{Registry: "reg.example"}, k)
	e.getenv = func(string) string { return "" }
	spec := toolSpecFor(t, "main")
	entry := common.Entry{Spec: spec}
	raw, err := e.podManifest("pod-1", entry, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if got := agentImage(t, raw); got != "img" {
		t.Errorf("agent image = %q, want the base", got)
	}
	if volumes, _ := renderedVolumes(t, e, entry); volumes[toolsVolume] == nil {
		t.Error("no tools emptyDir for the preflight to install into")
	}
	ctx := context.Background()
	ws, err := e.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "claude"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if shell.find("command -v 'claude'") < 0 {
		t.Fatalf("no preflight: %q", shell.scripts)
	}
}

func TestToolImageNeedsARegistryAndTools(t *testing.T) {
	def := core.Definition{Dir: t.TempDir(), Factory: core.FactoryConfig{Name: "fx",
		Environments: map[string]core.EnvironmentSpec{"main": {Tools: []string{"gh"}}, "bare": {}}}}
	def.Factory = runtimekit.Set(def.Factory, runtimekit.Declared{Tools: map[string]runtimekit.ToolSpec{"gh": {Config: map[string]any{"npm": []any{"gh@1"}}}}})
	e := newExec(t, Config{Registry: "reg.example"}, newFakeKube(t))
	spec, ref, ok := e.ToolImage(def, "main")
	if !ok || ref != "reg.example/"+common.ToolImageTag(spec) || spec.Base != "img" {
		t.Errorf("main = %v %q %+v", ok, ref, spec)
	}
	if _, _, ok := e.ToolImage(def, "bare"); ok {
		t.Error("an environment without tools gets no image")
	}
	if _, _, ok := newExec(t, Config{}, newFakeKube(t)).ToolImage(def, "main"); ok {
		t.Error("no registry, no image")
	}
	if _, err := NewWithRunner("fx", Config{Registry: "reg.example", PodTemplate: "t.yaml"}, []byte("kind: Pod\nspec: {containers: [{name: agent, image: x}]}\n"), newFakeKube(t).run); err == nil {
		t.Error("registry without image must be refused")
	}
}
