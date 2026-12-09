package local_test

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func TestLocalPlaceUnsupportedUnproducedKinds(t *testing.T) {
	f := newFixture(t, devScript)
	// Fixture uses local-git VCS and no merge effect, so pr.merged is neither polled nor derived.
	f.def.Workflow.Rules = []core.RawRule{{
		ID: "on-merge",
		On: []string{vcs.EventPRMerged},
		Do: effects{{"stage.set": "done"}},
	}}
	cw, err := core.Compile(f.def, f.reg)
	if err != nil {
		t.Fatal(err)
	}
	errs := core.ValidateAgainstRegistry(cw, f.reg, "local")
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), vcs.EventPRMerged) {
		t.Fatalf("expected unsupported %s on local-git without merge effect, got %v", vcs.EventPRMerged, errs)
	}

	// Adding a merge effect in the workflow derives pr.merged -> native.
	dev := f.def.Workflow.Nodes["dev"]
	dev.Outcomes["merged"] = core.OutcomeSpec{Do: effects{{vcs.EffectMerge: map[string]any{}}}}
	f.def.Workflow.Nodes["dev"] = dev
	cw, err = core.Compile(f.def, f.reg)
	if err != nil {
		t.Fatal(err)
	}
	if errs := core.ValidateAgainstRegistry(cw, f.reg, "local"); len(errs) != 0 {
		t.Fatalf("derived pr.merged should pass local placement, got %v", errs)
	}
}

func TestLocalPlaceTicketClosedUnsupported(t *testing.T) {
	f := newFixture(t, devScript)
	f.def.Workflow.Rules = []core.RawRule{{
		ID: "on-close",
		On: []string{trackerkit.EventTicketClosed},
		Do: effects{{"stage.set": "done"}},
	}}
	cw, err := core.Compile(f.def, f.reg)
	if err != nil {
		t.Fatal(err)
	}
	errs := core.ValidateAgainstRegistry(cw, f.reg, "local")
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), trackerkit.EventTicketClosed) {
		t.Fatalf("expected unsupported %s on local, got %v", trackerkit.EventTicketClosed, errs)
	}
}

func TestLocalPlacePluginKindRequiresProducer(t *testing.T) {
	f := newFixture(t, devScript)
	f.reg.RegisterDomain(core.Domain{
		Name:   "acme",
		Events: []core.EventSpec{{Kind: "acme.ping", Description: "an acme ping", Taskless: true}},
	})
	f.def.Workflow.Nodes["pinged"] = core.NodeSpec{
		Agent:  "dev",
		On:     []string{"acme.ping"},
		Config: map[string]any{"output": "read-only"},
	}
	cw, err := core.Compile(f.def, f.reg)
	if err != nil {
		t.Fatal(err)
	}
	errs := core.ValidateAgainstRegistry(cw, f.reg, "local")
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "acme.ping") {
		t.Fatalf("expected unsupported acme.ping without EventProducer, got %v", errs)
	}

	core.RegisterEventProducer(f.reg, "acme", func(core.Definition, string, map[string]any) []string {
		return []string{"acme.ping"}
	})
	if errs := core.ValidateAgainstRegistry(cw, f.reg, "local"); len(errs) != 0 {
		t.Fatalf("expected acme.ping native with EventProducer, got %v", errs)
	}
}

func TestLocalPlaceWebhookRequiresConfig(t *testing.T) {
	f := newFixture(t, devScript)
	f.def.Workflow.Rules = []core.RawRule{{
		ID: "on-hook",
		On: []string{triggerkit.EventWebhook},
		Do: effects{{"stage.set": "done"}},
	}}
	cw, err := core.Compile(f.def, f.reg)
	if err != nil {
		t.Fatal(err)
	}
	errs := core.ValidateAgainstRegistry(cw, f.reg, "local")
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), triggerkit.EventWebhook) {
		t.Fatalf("expected unsupported webhook without webhooks/listen_addr, got %v", errs)
	}

	f.def.Factory.Config[triggerkit.SectionWebhooks] = map[string]any{"ci": map[string]any{"path": "/ci"}}
	cw, err = core.Compile(f.def, f.reg)
	if err != nil {
		t.Fatal(err)
	}
	if errs := core.ValidateAgainstRegistry(cw, f.reg, "local"); len(errs) != 0 {
		t.Fatalf("expected webhook native once configured, got %v", errs)
	}
}
