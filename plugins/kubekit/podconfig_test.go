package kubekit

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestToolImageNeedsARegistryAndTools(t *testing.T) {
	def := core.Definition{Dir: t.TempDir(), Factory: core.FactoryConfig{Name: "fx",
		Environments: map[string]core.EnvironmentSpec{"main": {Tools: []string{"gh"}}, "bare": {}}}}
	def.Factory = runtimekit.Set(def.Factory, runtimekit.Declared{Tools: map[string]runtimekit.ToolSpec{"gh": {Config: map[string]any{"npm": []any{"gh@1"}}}}})
	getenv := func(string) string { return "" }
	c := PodConfig{Image: "img", Registry: "reg.example/"}
	if err := c.NormalizeRegistry(); err != nil {
		t.Fatal(err)
	}
	spec, ref, ok := c.ToolImage(def, "main", getenv)
	if !ok || ref != "reg.example/"+common.ToolImageTag(spec) || spec.Base != "img" {
		t.Errorf("main = %v %q %+v", ok, ref, spec)
	}
	if _, _, ok := c.ToolImage(def, "bare", getenv); ok {
		t.Error("an environment without tools gets no image")
	}
	if _, _, ok := (PodConfig{Image: "img"}).ToolImage(def, "main", getenv); ok {
		t.Error("no registry, no image")
	}
}

func TestNormalizeRegistryRefusesWhatDeployCannotPush(t *testing.T) {
	for _, c := range []PodConfig{{Registry: "reg.example"}, {Image: "img", Registry: "reg example"}} {
		if err := c.NormalizeRegistry(); err == nil {
			t.Errorf("%+v: want an error", c)
		}
	}
}
