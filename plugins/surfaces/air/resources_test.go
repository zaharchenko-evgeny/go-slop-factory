package air_test

import (
	"context"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestAirResourceProfilesAndClearingInstanceType(t *testing.T) {
	e := newEnv(t)
	// Replace legacy vm with named resource profile
	env := e.def.Factory.Environments["main"]
	delete(env.Config, "vm")
	env.Config["resources"] = "heavy"
	e.def.Factory.Environments["main"] = env

	rk := runtimekit.Config(e.def)
	rk.Defaults.Resources = "small"
	rk.Resources = map[string]runtimekit.ResourceProfile{
		"small": {Bindings: map[string]any{"air": "small"}},
		"heavy": {Bindings: map[string]any{"air": "xlarge-df"}},
	}
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)

	e.apply()
	if got := e.fake.env("fx/main")["instanceTypeKey"]; got != "xlarge-df" {
		t.Fatalf("instanceTypeKey = %#v, want xlarge-df", got)
	}

	// Dropping env.resources falls back to defaults.resources ("small")
	env = e.def.Factory.Environments["main"]
	delete(env.Config, "resources")
	e.def.Factory.Environments["main"] = env

	plan, err := e.surf.Plan(context.Background(), e.def)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan, "environment")["fx/main"]; got != "update" {
		t.Fatalf("plan after fallback = %q, want update", got)
	}
	e.apply()
	if got := e.fake.env("fx/main")["instanceTypeKey"]; got != "small" {
		t.Fatalf("instanceTypeKey after fallback = %#v, want small", got)
	}

	// Dropping defaults.resources clears instanceTypeKey on Air
	rk = runtimekit.Config(e.def)
	rk.Defaults.Resources = ""
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)

	plan, err = e.surf.Plan(context.Background(), e.def)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan, "environment")["fx/main"]; got != "update" {
		t.Fatalf("plan after clearing resources = %q, want update", got)
	}
	e.apply()
	if got := e.fake.env("fx/main")["instanceTypeKey"]; got != nil {
		t.Fatalf("instanceTypeKey after clear = %#v, want nil", got)
	}
	plan, err = e.surf.Plan(context.Background(), e.def)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan, "environment")["fx/main"]; got != "noop" {
		t.Fatalf("plan after converged clear = %q, want noop", got)
	}
}

func TestAirRejectsVMAndResourcesConflictAndBadBinding(t *testing.T) {
	e := newEnv(t)
	env := e.def.Factory.Environments["main"]
	env.Config["vm"] = "large"
	env.Config["resources"] = "heavy"
	e.def.Factory.Environments["main"] = env

	rk := runtimekit.Config(e.def)
	rk.Resources = map[string]runtimekit.ResourceProfile{
		"heavy": {Bindings: map[string]any{"air": "bad key"}},
	}
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)

	cw, err := core.Compile(e.def, e.reg)
	if err != nil {
		t.Fatal(err)
	}
	errs := core.ValidateAgainstRegistry(cw, e.reg, "air")
	joined := ""
	for _, err := range errs {
		joined += err.Error() + "\n"
	}
	for _, want := range []string{"cannot set both vm and resources", "invalid instanceTypeKey"} {
		if !strings.Contains(joined, want) {
			t.Errorf("errs = %q, want %q", joined, want)
		}
	}
}
