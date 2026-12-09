package air_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

// declareAcme adds a third-party domain with a taskless kind (acme.ping) and a pollable one
// (acme.poll). With mapped, the domain also registers its own Air mapper; Air needs no edit.
func declareAcme(e *env, mapped bool) {
	e.reg.RegisterDomain(core.Domain{Name: "acme", Events: []core.EventSpec{
		{Kind: "acme.ping", Description: "an acme ping", Taskless: true, Filters: []string{"channel"}},
		{Kind: "acme.poll", Description: "an acme poll", Pollable: true},
	}})
	if mapped {
		triggerkit.Register(e.reg, "acme", "", func(req triggerkit.Request) ([]triggerkit.Native, bool) {
			return triggerkit.One("acme", req.Event, triggerkit.Pick(req.Filters, "channel")), true
		})
	}
}

func (e *env) placed(node, kind string) core.Verdict {
	e.t.Helper()
	cw, err := core.Compile(e.def, e.reg)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, p := range e.surf.Place(cw) {
		if p.Environment == "main" && p.Node == node && p.Kind == kind {
			return p.Verdict
		}
	}
	e.t.Fatalf("no placement for %s %s", node, kind)
	return ""
}

func TestPluginKindWithItsOwnMapperIsDeployedNatively(t *testing.T) {
	e := newEnv(t)
	declareAcme(e, true)
	e.def.Workflow.Nodes["ping"] = core.NodeSpec{Agent: "reviewer", On: []string{"acme.ping"}, Filters: map[string]string{"channel": "ops"}}
	e.def.Workflow.Nodes["poll"] = core.NodeSpec{Agent: "reviewer", On: []string{"acme.poll"}}
	for _, node := range []string{"ping", "poll"} {
		if v := e.placed(node, "acme."+node); v != core.VerdictNative {
			t.Errorf("%s placed %q, want native", node, v)
		}
	}
	e.apply()
	want := []any{obj{"triggerType": "EVENT", "source": "acme", "eventType": "acme.ping", "filters": obj{"channel": "ops"}}}
	if got := strip(e.fake.auto("fx/ping@main")["triggers"], "id"); !reflect.DeepEqual(got, want) {
		t.Fatalf("ping triggers = %v, want %v", got, want)
	}
	if got := e.fake.auto("fx/poll@main")["triggers"].([]any); len(got) != 1 {
		t.Fatalf("poll triggers = %v", got)
	}
}

func TestPluginKindWithoutMapperFailsOnANode(t *testing.T) {
	e := newEnv(t)
	declareAcme(e, false)
	e.def.Workflow.Nodes["poll"] = core.NodeSpec{Agent: "reviewer", On: []string{"acme.poll"}}
	if v := e.placed("poll", "acme.poll"); v != core.VerdictUnsupported {
		t.Fatalf("a pollable, task-bound kind without a mapper is %q on a node, want unsupported: the reconcile pass cannot start it", v)
	}
	if _, err := e.surf.Plan(context.Background(), e.def); err == nil || !strings.Contains(err.Error(), `node "poll"`) {
		t.Fatalf("plan error = %v", err)
	}
	delete(e.def.Workflow.Nodes, "poll")

	before := e.requests()
	e.def.Workflow.Nodes["ping"] = core.NodeSpec{Agent: "reviewer", On: []string{"acme.ping"}}
	if v := e.placed("ping", "acme.ping"); v != core.VerdictUnsupported {
		t.Fatalf("a taskless kind without a mapper is %q: a probe has no task to find it", v)
	}
	_, err := e.surf.Plan(context.Background(), e.def)
	if err == nil || !strings.Contains(err.Error(), `"acme.ping"`) || !strings.Contains(err.Error(), "no task") {
		t.Fatalf("plan error = %v", err)
	}
	if n := e.requests(); n != before {
		t.Fatalf("Air got %d requests while the failing plan validated", n-before)
	}
}

// Every trigger placed native must reach Air as a deployed trigger (or a chain on an upstream
// automation): placement and deploy read the same function and must not disagree.
func TestEveryNativePlacementHasADeployedTrigger(t *testing.T) {
	e := newEnv(t)
	declareAcme(e, true)
	e.def.Workflow.Nodes["ping"] = core.NodeSpec{Agent: "reviewer", On: []string{"acme.ping", "acme.poll"}}
	e.def.Workflow.Nodes["hook"] = core.NodeSpec{Agent: "reviewer", On: []string{triggerkit.EventWebhook}}
	e.def.Workflow.Nodes["cron"] = core.NodeSpec{Agent: "reviewer", On: []string{core.EventScheduleTick}, Config: map[string]any{"schedule": "*/10 * * * *"}}
	e.def.Workflow.Nodes["next"] = core.NodeSpec{Agent: "reviewer", After: []string{"dev"}}
	cw, err := core.Compile(e.def, e.reg)
	if err != nil {
		t.Fatal(err)
	}
	e.apply()
	checked := 0
	for _, p := range e.surf.Place(cw) {
		if p.Verdict != core.VerdictNative || strings.HasPrefix(p.Node, core.RuleSitePrefix) || p.Kind == core.EventManual {
			continue // a rule is applied by the run's own report; a manual start needs no trigger
		}
		auto := e.fake.auto("fx/" + p.Node + "@" + p.Environment)
		if auto == nil || len(auto["triggers"].([]any)) == 0 {
			t.Errorf("%s %s in %s is native but Air has no trigger: %v", p.Node, p.Kind, p.Environment, auto)
		}
		checked++
	}
	if checked < 5 {
		t.Fatalf("only %d native placements checked", checked)
	}
}
