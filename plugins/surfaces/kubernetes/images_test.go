package kubernetes_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

var toolsFactoryYAML = strings.NewReplacer(
	"  main: {tracker: main}\n", "  main: {tracker: main, tools: [gh]}\n  bare: {tracker: main}\ntools:\n  gh: {npm: [gh@1]}\n",
	"{type: pod, image: alpine/git}", "{type: pod, image: alpine/git, registry: reg.example/team}",
).Replace(factoryYAML)

type fakeDocker struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeDocker) run(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(args, " "))
	if args[0] == "image" {
		return "", errors.New("no such image")
	}
	return "", nil
}

// imageCluster is cluster("1") whose definition ConfigMap names deployed, or is missing when nil.
func imageCluster(deployed map[string]string) func(string, string) (string, int, error) {
	base := cluster("1")
	return func(line, in string) (string, int, error) {
		if !strings.HasPrefix(line, "get configmap factory-demo-definition -o json") {
			return base(line, in)
		}
		if deployed == nil {
			return "", 1, notFound()
		}
		data := map[string]string{}
		if _, err := kubekit.AddImages(data, nil, deployed); err != nil {
			return "", 1, err
		}
		b, _ := json.Marshal(map[string]any{"data": data})
		return string(b), 0, nil
	}
}

func newImageSurface(t *testing.T, deployed map[string]string) (*fakeKube, *fakeDocker, func() (core.Plan, error), func() error) {
	t.Helper()
	engine := filepath.Join(t.TempDir(), "factory")
	if err := os.WriteFile(engine, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(runtimekit.FactoryLinuxBinEnv, engine)
	kube, docker := &fakeKube{reply: imageCluster(deployed)}, &fakeDocker{}
	s, def := newSurfaceFrom(t, toolsFactoryYAML, kube, nil)
	s.SetDocker(docker.run)
	ctx := context.Background()
	return kube, docker, func() (core.Plan, error) { return s.Plan(ctx, def) }, func() error { return s.Apply(ctx, def, core.Plan{}) }
}

func imageItems(plan core.Plan) []core.PlanItem {
	var out []core.PlanItem
	for _, it := range plan.Items {
		if it.Kind == "Image" {
			out = append(out, it)
		}
	}
	return out
}

func TestPlanListsTheToolImagesDeployBuilds(t *testing.T) {
	_, docker, plan, _ := newImageSurface(t, nil)
	p, err := plan()
	if err != nil {
		t.Fatal(err)
	}
	items := imageItems(p)
	if len(items) != 1 || items[0].Action != "create" || !strings.HasPrefix(items[0].Name, "reg.example/team/factory-demo-main:") {
		t.Fatalf("image items = %+v (the bare environment has no tools)", items)
	}
	if len(docker.calls) != 0 {
		t.Errorf("plan must not build: %v", docker.calls)
	}
}

func TestApplyBuildsAndPushesANewToolImageOnce(t *testing.T) {
	_, _, plan, _ := newImageSurface(t, nil)
	p, err := plan()
	if err != nil {
		t.Fatal(err)
	}
	ref := imageItems(p)[0].Name
	tag := strings.TrimPrefix(ref, "reg.example/team/")

	kube, docker, _, apply := newImageSurface(t, nil)
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	var builds, pushes int
	for _, c := range docker.calls {
		builds += boolInt(strings.HasPrefix(c, "build -t "+tag+" "))
		pushes += boolInt(c == "push "+ref)
	}
	if builds != 1 || pushes != 1 || !slices.Contains(docker.calls, "tag "+tag+" "+ref) {
		t.Fatalf("docker calls = %v", docker.calls)
	}
	if cm := kube.stdinOf("apply "); !strings.Contains(cm, kubekit.ImagesKey) || !strings.Contains(cm, ref) {
		t.Errorf("the ConfigMap does not name the pushed image: %s", cm)
	}
}

func TestApplyPushesNothingForAnUnchangedToolImage(t *testing.T) {
	_, _, plan, _ := newImageSurface(t, nil)
	p, err := plan()
	if err != nil {
		t.Fatal(err)
	}
	ref := imageItems(p)[0].Name

	kube, docker, plan, apply := newImageSurface(t, map[string]string{"main": ref})
	if p, err = plan(); err != nil {
		t.Fatal(err)
	}
	if items := imageItems(p); len(items) != 1 || items[0].Action != "noop" {
		t.Errorf("image items = %+v", items)
	}
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	if len(docker.calls) != 0 {
		t.Errorf("an unchanged image was built or pushed: %v", docker.calls)
	}
	if cm := kube.stdinOf("apply "); !strings.Contains(cm, ref) {
		t.Errorf("the ConfigMap lost the deployed image: %s", cm)
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
