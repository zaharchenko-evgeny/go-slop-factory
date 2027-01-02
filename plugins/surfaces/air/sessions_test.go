package air_test

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

func (e *env) agent(name string, change func(*runtimekit.AgentSpec)) {
	rk := runtimekit.Config(e.def)
	a := rk.Agents[name]
	change(&a)
	rk.Agents[name] = a
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)
}

// A script has no agent of its own, so a session of the default agent runs one command, and the prompt
// neither repeats the script nor asks for an outcome.
func TestScriptNodeIsASessionThatRunsOneCommand(t *testing.T) {
	e := newEnv(t)
	e.agent("dev", func(a *runtimekit.AgentSpec) {
		a.Harness, a.Settings = "shell", map[string]any{"command": "make test-secret-target"}
	})
	e.apply()
	a := e.fake.auto("fx/dev@main")
	if a == nil {
		t.Fatalf("no automation for the script: %v", e.fake.autos)
	}
	prompt, _ := a["prompt"].(string)
	if !strings.Contains(prompt, "FACTORY_NODE=dev FACTORY_TASK=<id> factory script") || strings.Contains(prompt, "test-secret-target") || strings.Contains(prompt, "factory outcome") {
		t.Errorf("prompt:\n%s", prompt)
	}
	if model, _ := a["agentAndModel"].(obj); a["executor"] != "AGENT" || model["agentId"] != "claude" {
		t.Errorf("executor %v, agent %v", a["executor"], a["agentAndModel"])
	}

	rk := runtimekit.Config(e.def)
	rk.Defaults.Harness = "shell"
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)
	if _, err := e.newSurface().Plan(context.Background(), e.def); err == nil || !strings.Contains(err.Error(), "set defaults.harness") {
		t.Errorf("error %v", err)
	}
}

// A rule has no automation, so the webhook that starts a process gets one that hands it to the rules.
func TestWebhookOfARuleGetsAnAutomation(t *testing.T) {
	e := newEnv(t)
	e.def.Factory.Config["webhooks"] = map[string]any{"mail": map[string]any{}}
	e.apply()
	if a := e.fake.auto("fx/webhook-mail"); a != nil {
		t.Fatalf("no rule listens, yet there is %v", a)
	}
	e.def.Workflow.Rules = append(e.def.Workflow.Rules, core.RawRule{ID: "mail", On: []string{triggerkit.EventWebhook},
		Do: []map[string]any{{"task.create": map[string]any{"key": "$event.payload.id", "title": "$event.payload.subject", "stage": "in-review"}}}})
	cw, err := core.Compile(e.def, e.reg)
	if err != nil {
		t.Fatal(err)
	}
	if got := e.surf.Place(cw); !placedNative(got, "rule:mail", triggerkit.EventWebhook) {
		t.Errorf("placements %+v", got)
	}
	e.apply()
	a := e.fake.auto("fx/webhook-mail")
	if a == nil || !reflect.DeepEqual(strip(a["triggers"], "id"), []any{obj{"triggerType": "WEBHOOK"}}) {
		t.Fatalf("automation %v", a)
	}
	if prompt, _ := a["prompt"].(string); !strings.Contains(prompt, "factory trigger mail --local") {
		t.Errorf("prompt:\n%s", prompt)
	}
}

func placedNative(all []core.Placement, node, kind string) bool {
	for _, p := range all {
		if p.Node == node && p.Kind == kind {
			return p.Verdict == core.VerdictNative
		}
	}
	return false
}
