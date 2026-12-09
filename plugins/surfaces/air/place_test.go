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

func (e *env) place() map[string]core.Placement {
	e.t.Helper()
	cw, err := core.Compile(e.def, e.reg)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]core.Placement{}
	for _, p := range e.surf.Place(cw) {
		if p.Environment == "main" {
			out[p.Node+" "+p.Kind] = p
		}
	}
	return out
}

// A rule applies inside the reconcile pass, so a pollable rule kind is bridged. A node start is
// never bridged: the pass cannot start it, so the same kind on a node is unsupported.
func TestPollableRuleIsBridgedAndPollableNodeIsNot(t *testing.T) {
	e := newEnv(t)
	declareQueue(e)
	e.def.Workflow.Rules = append(e.def.Workflow.Rules, core.RawRule{ID: "poll", On: []string{"queue.polled"}, Do: []map[string]any{{"label.set": "seen"}}})
	got := e.place()
	for key, want := range map[string]core.Verdict{
		"rule:poll queue.polled": core.VerdictBridged,
		"dev schedule.tick":      core.VerdictNative, // its own cron
		"dev stage.changed":      core.VerdictNative,
		"rule:tag stage.changed": core.VerdictBridged,
	} {
		if got[key].Verdict != want {
			t.Errorf("%s = %q, want %q", key, got[key].Verdict, want)
		}
	}
	if _, err := e.surf.Plan(context.Background(), e.def); err != nil {
		t.Fatalf("a bridged rule must not block the plan: %v", err)
	}
	e.def.Workflow.Nodes["review"] = core.NodeSpec{Agent: "reviewer", On: []string{"queue.polled"}}
	if p := e.place()["review queue.polled"]; p.Verdict != core.VerdictUnsupported || p.Fix == "" {
		t.Fatalf("a pollable node kind = %+v, want unsupported with a fix", p)
	}
}

// A node that lists schedule.tick without a schedule: of its own needs the heartbeat cron.
func TestHeartbeatNodeIsNativeOnlyWithHeartbeat(t *testing.T) {
	e := newEnv(t)
	e.def.Workflow.Nodes["beat"] = core.NodeSpec{Agent: "reviewer", On: []string{core.EventScheduleTick}}
	p := e.place()["beat schedule.tick"]
	if p.Verdict != core.VerdictUnsupported || !strings.Contains(p.Fix, "surfaces.air.heartbeat") || !strings.Contains(p.Fix, "drop schedule.tick from on:") {
		t.Fatalf("without a heartbeat = %+v", p)
	}
	_, err := e.surf.Plan(context.Background(), e.def)
	if err == nil || !strings.Contains(err.Error(), `node "beat"`) || !strings.Contains(err.Error(), `"schedule.tick"`) || !strings.Contains(err.Error(), "surfaces.air.heartbeat") {
		t.Fatalf("plan error = %v", err)
	}
	if n := e.requests(); n != 0 {
		t.Fatalf("Air got %d requests before validation failed", n)
	}

	e.def.Factory.Surfaces["air"].Config["heartbeat"] = "*/30 * * * *"
	e.surf = e.newSurface()
	if p := e.place()["beat schedule.tick"]; p.Verdict != core.VerdictNative {
		t.Fatalf("with a heartbeat = %+v", p)
	}
	e.apply()
	trigs := strip(e.fake.auto("fx/beat@main")["triggers"], "id").([]any)
	if len(trigs) != 1 || trigs[0].(obj)["triggerType"] != "SCHEDULED" || trigs[0].(obj)["cronExpression"] != "*/30 * * * *" {
		t.Fatalf("beat triggers = %v", trigs)
	}
	if prompt, _ := e.fake.auto("fx/beat@main")["prompt"].(string); !strings.Contains(prompt, "tick --node beat --env main --dry-run") {
		t.Fatalf("beat prompt = %q", prompt)
	}
	// the node with its own schedule is unaffected by the heartbeat
	if prompt, _ := e.fake.auto("fx/dev@main")["prompt"].(string); strings.Contains(prompt, "tick --node") {
		t.Fatalf("dev prompt = %q", prompt)
	}

	e.def.Factory.Surfaces["air"].Config["heartbeat"] = "not a cron"
	if _, err := e.newSurface().Plan(context.Background(), e.def); err == nil || !strings.Contains(err.Error(), "surfaces.air.heartbeat") {
		t.Fatalf("a bad heartbeat must fail: %v", err)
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
