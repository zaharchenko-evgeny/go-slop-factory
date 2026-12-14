package air_test

import (
	"context"
	"slices"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Air starts before the orchestrator exists: the pinned engine and the environment's tools must be
// downloadable under an allowlist, and the startup script needs FACTORY_ENV.
func TestAirAllowlistAddsEngineAndToolHosts(t *testing.T) {
	e := newEnv(t)
	rk := runtimekit.Config(e.def)
	rk.Engine = runtimekit.EngineSpec{Version: "1.2.3"}
	rk.Tools = map[string]runtimekit.ToolSpec{"down": {Bin: []runtimekit.BinToolSpec{{URL: "https://tools.example/x.tgz"}}}}
	ag := rk.Agents["dev"]
	ag.Tools = []string{"down"}
	ag.Env = map[string]runtimekit.EnvVarSpec{"FACTORY_ENV": {Value: "wrong"}}
	rk.Agents["dev"] = ag
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)

	e.apply()
	envBody := e.fake.env("fx/main")
	var domains []string
	for _, raw := range envBody["allowedDomains"].([]any) {
		domains = append(domains, raw.(string))
	}
	for _, want := range []string{"github.com", "release-assets.githubusercontent.com", "tools.example", "proxy.golang.org"} {
		if !slices.Contains(domains, want) {
			t.Errorf("allowedDomains = %v, want %q", domains, want)
		}
	}

	vars := map[string]string{}
	for _, raw := range envBody["variables"].([]any) {
		v := raw.(obj)
		vars[v["key"].(string)] = v["value"].(string)
	}
	if got := vars["FACTORY_ENV"]; got != "main" {
		t.Errorf("FACTORY_ENV = %q, want the environment name", got)
	}
}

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
