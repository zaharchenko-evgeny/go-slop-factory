package runtimekit_test

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestResourceProfileResolutionAndValidation(t *testing.T) {
	fc := core.FactoryConfig{
		Name: "fx",
		Environments: map[string]core.EnvironmentSpec{
			"docs":   {},
			"jbeval": {Config: map[string]any{"resources": "heavy"}},
		},
	}
	fc = runtimekit.Set(fc, runtimekit.Declared{
		Defaults: runtimekit.DefaultsConfig{Resources: "small"},
		Resources: map[string]runtimekit.ResourceProfile{
			"small": {Bindings: map[string]any{"air": "small"}},
			"heavy": {Bindings: map[string]any{"air": "xlarge-df"}},
		},
	})
	def := core.Definition{Factory: fc}

	name, rp, ok, err := runtimekit.ResourceProfileOf(def, "docs")
	if err != nil || !ok || name != "small" {
		t.Fatalf("docs = %q %v %v", name, ok, err)
	}
	var airKey string
	if found, err := rp.DecodeBinding("air", &airKey); err != nil || !found || airKey != "small" {
		t.Fatalf("docs air = %q %v %v", airKey, found, err)
	}

	name, rp, ok, err = runtimekit.ResourceProfileOf(def, "jbeval")
	if err != nil || !ok || name != "heavy" {
		t.Fatalf("jbeval = %q %v %v", name, ok, err)
	}
	if found, err := rp.DecodeBinding("air", &airKey); err != nil || !found || airKey != "xlarge-df" {
		t.Fatalf("jbeval air = %q %v %v", airKey, found, err)
	}

	// Unknown profile fails validation
	badFC := runtimekit.Set(core.FactoryConfig{
		Name: "fx",
		Environments: map[string]core.EnvironmentSpec{
			"jbeval": {Config: map[string]any{"resources": "missing"}},
		},
	}, runtimekit.Declared{Defaults: runtimekit.DefaultsConfig{Resources: "also-missing"}})
	reg := core.NewRegistry()
	_ = runtimekit.Plugin().Register(reg)
	cw, err := core.Compile(core.Definition{Factory: badFC, Workflow: core.WorkflowConfig{Stages: core.StagesConfig{Final: []string{"done"}}}}, reg)
	if err != nil {
		t.Fatal(err)
	}
	errs := core.ValidateAgainstRegistry(cw, reg, "")
	joined := ""
	for _, e := range errs {
		joined += e.Error() + "\n"
	}
	for _, want := range []string{`defaults: unknown resource profile "also-missing"`, `environment "jbeval": unknown resource profile "missing"`} {
		if !strings.Contains(joined, want) {
			t.Errorf("validate errs = %q, want %q", joined, want)
		}
	}
}
