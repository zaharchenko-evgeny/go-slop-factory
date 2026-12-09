package core_test

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestProviderDocRegistry(t *testing.T) {
	r := core.NewRegistry()
	core.RegisterProviderDoc(nil, core.ProviderDoc{Kind: "tracker", Name: "x"}) // no panic
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: "", Name: "x"})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: "tracker", Name: ""})
	if got := core.ListProviderDocs(r, ""); len(got) != 0 {
		t.Fatalf("empty kind/name stored: %v", got)
	}

	for _, d := range []core.ProviderDoc{
		{Kind: core.DocKindVCS, Name: "github", Summary: "gh"},
		{Kind: core.DocKindTracker, Name: "sqlite", Summary: "sq"},
		{Kind: core.DocKindTracker, Name: "markdown", Summary: "md", Caps: map[string]any{"local": true}},
		{Kind: core.DocKindSurface, Name: "air"},
	} {
		core.RegisterProviderDoc(r, d)
	}

	d, ok := core.LookupProviderDoc(r, core.DocKindTracker, "markdown")
	if !ok || d.Summary != "md" || d.Caps["local"] != true {
		t.Fatalf("lookup markdown = %+v, %v", d, ok)
	}
	if _, ok := core.LookupProviderDoc(r, core.DocKindVCS, "markdown"); ok {
		t.Fatal("lookup crossed kinds")
	}
	if _, ok := core.LookupProviderDoc(nil, core.DocKindVCS, "github"); ok {
		t.Fatal("nil registry lookup found a doc")
	}

	names := func(ds []core.ProviderDoc) []string {
		var out []string
		for _, d := range ds {
			out = append(out, d.Kind+"/"+d.Name)
		}
		return out
	}
	if got, want := names(core.ListProviderDocs(r, "")), []string{"surface/air", "tracker/markdown", "tracker/sqlite", "vcs/github"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("list all = %v, want %v", got, want)
	}
	if got, want := names(core.ListProviderDocs(r, core.DocKindTracker)), []string{"tracker/markdown", "tracker/sqlite"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("list trackers = %v, want %v", got, want)
	}
	if got := core.ListProviderDocs(r, core.DocKindAgent); len(got) != 0 {
		t.Fatalf("list agents = %v", got)
	}
}

func TestCapsMap(t *testing.T) {
	got := runtimekit.CapsMap(runtimekit.Caps{Isolation: "container", NetworkPolicy: true})
	want := map[string]any{"isolation": "container", "network_policy": true, "read_only_mount": false}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CapsMap = %v, want %v", got, want)
	}
}

func TestDescribeProviderDoc(t *testing.T) {
	r := core.NewRegistry()
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindExecutor, Name: "static", Caps: map[string]any{"isolation": "host"}})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindSurface, Name: "dyn", Caps: map[string]any{"a": 1},
		CapsFunc: func(reg *core.Registry) map[string]any { return map[string]any{"b": len(reg.ListTrackers())} }})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindSurface, Name: "only-func",
		CapsFunc: func(*core.Registry) map[string]any { return map[string]any{"c": true} }})

	if _, ok := core.DescribeProviderDoc(r, core.DocKindSurface, "missing"); ok {
		t.Fatal("missing doc described")
	}
	if _, ok := core.DescribeProviderDoc(nil, core.DocKindSurface, "dyn"); ok {
		t.Fatal("nil registry described a doc")
	}
	d, ok := core.DescribeProviderDoc(r, core.DocKindExecutor, "static")
	if !ok || !reflect.DeepEqual(d.Caps, map[string]any{"isolation": "host"}) || d.CapsFunc != nil {
		t.Fatalf("static = %+v, %v", d, ok)
	}
	d, ok = core.DescribeProviderDoc(r, core.DocKindSurface, "dyn")
	if !ok || !reflect.DeepEqual(d.Caps, map[string]any{"a": 1, "b": 0}) || d.CapsFunc != nil {
		t.Fatalf("dyn = %+v, %v", d, ok)
	}
	if d, _ = core.DescribeProviderDoc(r, core.DocKindSurface, "only-func"); !reflect.DeepEqual(d.Caps, map[string]any{"c": true}) {
		t.Fatalf("only-func = %+v", d)
	}

	d.Caps["mutated"] = true
	stored, _ := core.LookupProviderDoc(r, core.DocKindSurface, "dyn")
	if !reflect.DeepEqual(stored.Caps, map[string]any{"a": 1}) || stored.CapsFunc == nil {
		t.Fatalf("stored doc changed: %+v", stored)
	}
	if stored, _ = core.LookupProviderDoc(r, core.DocKindSurface, "only-func"); stored.Caps != nil {
		t.Fatalf("stored only-func caps changed: %v", stored.Caps)
	}
}

func TestNormalizeDocKind(t *testing.T) {
	cases := map[string]string{
		"tracker": core.DocKindTracker, "Trackers": core.DocKindTracker,
		"vcs":     core.DocKindVCS,
		"surface": core.DocKindSurface, "surfaces": core.DocKindSurface,
		"executor": core.DocKindExecutor, "executors": core.DocKindExecutor,
		"agent": core.DocKindAgent, "agents": core.DocKindAgent,
		"journal": core.DocKindJournal, "journals": core.DocKindJournal,
		"effect_handler": core.DocKindEffectHandler, "effect-handlers": core.DocKindEffectHandler,
		"effect": core.DocKindEffectHandler, "effects": core.DocKindEffectHandler,
		"notification-channel": core.DocKindNotificationChannel, "notification_channels": core.DocKindNotificationChannel,
		"channel": core.DocKindNotificationChannel, "channels": core.DocKindNotificationChannel,
		"event-source": core.DocKindEventSource, "event_sources": core.DocKindEventSource,
		"trigger": core.DocKindEventSource, "triggers": core.DocKindEventSource,
		"observer": core.DocKindObserver, "observers": core.DocKindObserver,
		"evaluator": core.DocKindEvaluator, "evaluators": core.DocKindEvaluator,
		"run_stats": core.DocKindRunStats, "run-stats": core.DocKindRunStats,
	}
	for raw, want := range cases {
		got, err := core.NormalizeDocKind(raw)
		if err != nil || got != want {
			t.Errorf("NormalizeDocKind(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	if _, err := core.NormalizeDocKind("widgets"); err == nil {
		t.Fatal("unknown kind accepted")
	}
	if len(core.DocKinds()) != 12 {
		t.Fatalf("DocKinds = %v (want 12 kinds)", core.DocKinds())
	}
}

func TestExtractFencedYAML(t *testing.T) {
	md := "# Guide\r\n" +
		"```yaml factory\r\n" +
		"name: one\r\n" +
		"surface: local\r\n" +
		"```\r\n" +
		"text\n" +
		"```yaml\nname: untagged\n```\n" +
		"```yaml workflow\nstages: {final: [done]}\n```\n" +
		"```go\nname: code\n```\n" +
		"  ```yaml factory\n  name: two\n  ```\n" +
		"```yaml factory\nname: unterminated\n"
	got := core.ExtractFencedYAML(md, "factory")
	want := []string{"name: one\nsurface: local\n", "  name: two\n"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("factory blocks = %q, want %q", got, want)
	}
	var fc core.FactoryConfig
	if err := yaml.Unmarshal([]byte(got[0]), &fc); err != nil || fc.Name != "one" || fc.Surface != "local" {
		t.Fatalf("factory block does not decode: %+v, %v", fc, err)
	}

	wf := core.ExtractFencedYAML(md, "workflow")
	var wc core.WorkflowConfig
	if len(wf) != 1 || yaml.Unmarshal([]byte(wf[0]), &wc) != nil || !reflect.DeepEqual(wc.Stages.Final, []string{"done"}) {
		t.Fatalf("workflow blocks = %q (%+v)", wf, wc)
	}
	if got := core.ExtractFencedYAML(md, "missing"); len(got) != 0 {
		t.Fatalf("missing tag = %q", got)
	}
}
