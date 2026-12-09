package air_test

import (
	"context"
	"slices"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestAirProvisionsSecretsAndEgressFromEffectNeeds(t *testing.T) {
	e := newEnv(t)
	e.reg.RegisterDomain(core.Domain{
		Name: "pagerduty",
		Effects: []core.EffectSpec{{
			Kind:          "pagerduty.ack",
			DefaultTarget: "task",
			Needs:         []string{"secret:PD_TOKEN", "egress:events.pagerduty.com"},
		}},
	})
	t.Setenv("PD_TOKEN", "pd-secret-value")
	envSpec := e.def.Factory.Environments["main"]
	envSpec.Network = core.NetworkPolicy{Mode: "allowlist", Allow: []string{"api.github.com"}}
	e.def.Factory.Environments["main"] = envSpec
	node := e.def.Workflow.Nodes["dev"]
	node.Outcomes = map[string]core.OutcomeSpec{
		"acked": {Do: []map[string]any{{"pagerduty.ack": map[string]any{"incident": "1"}}}},
	}
	e.def.Workflow.Nodes["dev"] = node

	if err := e.surf.Apply(context.Background(), e.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	e.fake.mu.Lock()
	defer e.fake.mu.Unlock()
	var envBody map[string]any
	for _, body := range e.fake.envs {
		envBody = body
	}
	if envBody == nil {
		t.Fatal("expected env-config to be created")
	}
	rawDomains, _ := envBody["allowedDomains"].([]any)
	domains := make([]string, len(rawDomains))
	for i, d := range rawDomains {
		domains[i], _ = d.(string)
	}
	if !slices.Contains(domains, "api.github.com") || !slices.Contains(domains, "events.pagerduty.com") {
		t.Fatalf("allowedDomains = %v, want api.github.com and events.pagerduty.com", domains)
	}
	rawVars, _ := envBody["variables"].([]any)
	foundPD := false
	for _, v := range rawVars {
		m, _ := v.(map[string]any)
		if m["key"] == "PD_TOKEN" && m["value"] == "pd-secret-value" && m["isSecret"] == true {
			foundPD = true
		}
	}
	if !foundPD {
		t.Fatalf("PD_TOKEN secret not provisioned in variables: %#v", rawVars)
	}
}
