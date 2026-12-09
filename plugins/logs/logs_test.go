package logs_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/logs"
)

type sink struct {
	name    string
	mu      sync.Mutex
	n       int
	closed  bool
	failing bool
}

func (h *sink) Name() string    { return h.name }
func (h *sink) Kinds() []string { return []string{logs.EffectLogPut} }
func (h *sink) Apply(context.Context, core.Effect) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	if h.failing {
		return errors.New("disk full")
	}
	return nil
}
func (h *sink) Close() error { h.closed = true; return nil }

func engineWith(t *testing.T, factoryYAML string, sinks map[string]*sink, cfgs map[string]map[string]any) *core.Engine {
	t.Helper()
	var fc core.FactoryConfig
	if err := yaml.Unmarshal([]byte(factoryYAML), &fc); err != nil {
		t.Fatal(err)
	}
	fc.Name = "logs-test"
	reg := core.NewRegistry()
	if err := reg.Register(logs.Plugin()); err != nil {
		t.Fatal(err)
	}
	for name, h := range sinks {
		reg.RegisterEffectHandler(name, func(_ string, cfg map[string]any) (core.EffectHandler, error) {
			if cfgs != nil {
				cfgs[name] = cfg
			}
			return h, nil
		})
	}
	def := core.Definition{Factory: fc, Workflow: core.WorkflowConfig{Stages: core.StagesConfig{Final: []string{"done"}}}}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	return eng
}

func TestEverySinkReceivesLogPut(t *testing.T) {
	sinks := map[string]*sink{"jsonl": {name: "jsonl"}, "air": {name: "air"}}
	cfgs := map[string]map[string]any{}
	eng := engineWith(t, "logs: [jsonl, {name: air, path: /tmp/x.log}, unregistered]", sinks, cfgs)
	if cfgs["air"]["path"] != "/tmp/x.log" {
		t.Fatalf("mapping-form config not passed: %v", cfgs)
	}
	if _, err := eng.ApplyEffects(context.Background(), "env", core.Facts{}, []core.Effect{{Key: "k", Kind: logs.EffectLogPut}}, nil); err != nil {
		t.Fatal(err)
	}
	for name, h := range sinks {
		if h.n != 1 {
			t.Errorf("sink %s applied %d times, want 1", name, h.n)
		}
	}
}

func TestFailingSinkSurfacesAndEngineCloseClosesSinks(t *testing.T) {
	bad := &sink{name: "bad", failing: true}
	eng := engineWith(t, "logs: [bad]", map[string]*sink{"bad": bad}, nil)
	_, err := eng.ApplyEffects(context.Background(), "env", core.Facts{}, []core.Effect{{Key: "k", Kind: logs.EffectLogPut}}, nil)
	if err == nil || !strings.Contains(err.Error(), "disk full") || bad.n != 1 {
		t.Fatalf("want sink error, got %v (applied %d)", err, bad.n)
	}
	if err := eng.Close(); err != nil || !bad.closed {
		t.Fatalf("Close = %v, closed = %v", err, bad.closed)
	}
}

func TestSinkYAMLForms(t *testing.T) {
	var fc core.FactoryConfig
	if err := yaml.Unmarshal([]byte("logs: [air, {name: jsonl, path: /tmp/run.jsonl}]"), &fc); err != nil {
		t.Fatal(err)
	}
	got, err := logs.Sinks(fc)
	if err != nil || len(got) != 2 || got[0].Name != "air" || got[1].Name != "jsonl" || got[1].Config["path"] != "/tmp/run.jsonl" {
		t.Fatalf("Sinks = %+v, %v", got, err)
	}
	if err := yaml.Unmarshal([]byte("logs: [{path: x}]"), &fc); err != nil {
		t.Fatal(err)
	}
	if _, err := logs.Sinks(fc); err == nil {
		t.Fatal("a mapping without a name must fail")
	}
}
