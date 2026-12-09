package air_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// declareQueue adds a domain whose kinds no Air mapper serves; only "queue.polled" can be probed.
func declareQueue(e *env) {
	e.reg.RegisterDomain(core.Domain{Name: "queue", Events: []core.EventSpec{{Kind: "queue.message"}, {Kind: "queue.polled", Pollable: true}}})
}

func (e *env) requests() int {
	e.fake.mu.Lock()
	defer e.fake.mu.Unlock()
	return len(e.fake.requests)
}

func TestUnsupportedTriggerFailsPlanAndApplyBeforeAnyRequest(t *testing.T) {
	e := newEnv(t)
	declareQueue(e)
	e.def.Workflow.Nodes["review"] = core.NodeSpec{Agent: "reviewer", On: []string{"queue.message"}}
	ctx := context.Background()
	_, planErr := e.surf.Plan(ctx, e.def)
	applyErr := e.surf.Apply(ctx, e.def, core.Plan{})
	for _, err := range []error{planErr, applyErr} {
		if err == nil {
			t.Fatal("an event no Air trigger or probe can serve must fail")
		}
		for _, want := range []string{`node "review"`, "environment main", `"queue.message"`, `surface "air"`, "fix:"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q lacks %q", err, want)
			}
		}
	}
	if n := e.requests(); n != 0 {
		t.Fatalf("Air got %d requests before validation failed", n)
	}
}

func TestPollableTriggerIsBridgedNotDeployed(t *testing.T) {
	e := newEnv(t)
	declareQueue(e)
	e.def.Workflow.Nodes["review"] = core.NodeSpec{Agent: "reviewer", On: []string{"queue.polled"}}
	cw, err := core.Compile(e.def, e.reg)
	if err != nil {
		t.Fatal(err)
	}
	verdict := map[string]core.Verdict{}
	for _, p := range e.surf.Place(cw) {
		if p.Environment == "main" {
			verdict[p.Node+" "+p.Kind] = p.Verdict
		}
	}
	for key, want := range map[string]core.Verdict{
		"review queue.polled":    core.VerdictBridged,
		"dev schedule.tick":      core.VerdictNative, // its own cron
		"dev stage.changed":      core.VerdictNative,
		"rule:tag stage.changed": core.VerdictBridged,
	} {
		if got := verdict[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	plan, err := e.surf.Plan(context.Background(), e.def)
	if err != nil {
		t.Fatalf("a bridged trigger must not block the plan: %v", err)
	}
	var note string
	for _, it := range plan.Items {
		if it.Kind == "trigger" && it.Name == "fx/review@main" {
			note = it.Detail
		}
	}
	if !strings.Contains(note, `"queue.polled" is bridged`) {
		t.Fatalf("plan note = %q", note)
	}
}

func TestValidateRejectsLocalOnlyHarnessesAndHighIsolation(t *testing.T) {
	for _, h := range []string{"shell", "command"} {
		t.Run("harness_"+h, func(t *testing.T) {
			e := newEnv(t)
			rk := runtimekit.Config(e.def)
			a := rk.Agents["dev"]
			a.Harness = h
			rk.Agents["dev"] = a
			e.def.Factory = runtimekit.Set(e.def.Factory, rk)
			cw, err := core.Compile(e.def, e.reg)
			if err != nil {
				t.Fatal(err)
			}
			valErr := errors.Join(core.ValidateAgainstRegistry(cw, e.reg, "air")...)
			if valErr == nil || !strings.Contains(valErr.Error(), h) || !strings.Contains(valErr.Error(), `"air"`) {
				t.Fatalf("validate err = %v, want harness %q rejected on air", valErr, h)
			}
			ctx := context.Background()
			if _, err := e.surf.Plan(ctx, e.def); err == nil {
				t.Fatal("Plan must fail for local-only harness")
			}
			if err := e.surf.Apply(ctx, e.def, core.Plan{}); err == nil {
				t.Fatal("Apply must fail for local-only harness")
			}
			if n := e.requests(); n != 0 {
				t.Fatalf("Air got %d requests before validation failed", n)
			}
		})
	}

	t.Run("isolation_above_container", func(t *testing.T) {
		e := newEnv(t)
		e.reg.RegisterDomain(common.Domain())
		dev := e.def.Workflow.Nodes["dev"]
		dev.Config["min_isolation"] = "microvm"
		e.def.Workflow.Nodes["dev"] = dev
		cw, err := core.Compile(e.def, e.reg)
		if err != nil {
			t.Fatal(err)
		}
		valErr := errors.Join(core.ValidateAgainstRegistry(cw, e.reg, "air")...)
		if valErr == nil || !strings.Contains(valErr.Error(), `requires isolation "microvm", but surface "air" provides "container"`) {
			t.Fatalf("validate err = %v", valErr)
		}
		ctx := context.Background()
		if _, err := e.surf.Plan(ctx, e.def); err == nil {
			t.Fatal("Plan must fail for min_isolation above container")
		}
		if err := e.surf.Apply(ctx, e.def, core.Plan{}); err == nil {
			t.Fatal("Apply must fail for min_isolation above container")
		}
		if n := e.requests(); n != 0 {
			t.Fatalf("Air got %d requests before validation failed", n)
		}
	})

	for _, tier := range []string{"host", "container"} {
		t.Run("isolation_"+tier+"_allowed", func(t *testing.T) {
			e := newEnv(t)
			e.reg.RegisterDomain(common.Domain())
			dev := e.def.Workflow.Nodes["dev"]
			dev.Config["min_isolation"] = tier
			e.def.Workflow.Nodes["dev"] = dev
			cw, err := core.Compile(e.def, e.reg)
			if err != nil {
				t.Fatal(err)
			}
			if errs := core.ValidateAgainstRegistry(cw, e.reg, "air"); len(errs) != 0 {
				t.Fatalf("tier %q must pass on air, got %v", tier, errs)
			}
		})
	}
}
