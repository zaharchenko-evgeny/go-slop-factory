package executors_test

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors"
)

func TestPluginRegistersAllExecutorTypes(t *testing.T) {
	r := core.NewRegistry()
	if err := r.Register(executors.Plugin()); err != nil {
		t.Fatal(err)
	}
	if got, want := r.ListExecutors(), []string{"docker", "docker-sandbox", "worktree"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("executors = %v", got)
	}
	cases := map[string]core.Caps{
		"worktree":       {Isolation: "host"},
		"docker":         {Isolation: "container", NetworkPolicy: true, ReadOnlyMount: true},
		"docker-sandbox": {Isolation: "microvm", NetworkPolicy: true, ReadOnlyMount: true},
	}
	for typ, want := range cases {
		e, err := r.NewExecutor("fx", core.ExecutorConfig{Type: typ, Image: "img"})
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if e.Caps() != want {
			t.Errorf("%s caps = %+v", typ, e.Caps())
		}
		doc, ok := core.LookupProviderDoc(r, core.DocKindExecutor, typ)
		if !ok || doc.Caps["isolation"] != want.Isolation || doc.Caps["network_policy"] != want.NetworkPolicy || doc.Caps["read_only_mount"] != want.ReadOnlyMount {
			t.Errorf("%s doc caps = %+v (%v)", typ, doc.Caps, ok)
		}
		blocks := core.ExtractFencedYAML(doc.Doc, "factory")
		if len(blocks) == 0 {
			t.Errorf("%s doc has no factory example", typ)
		}
		for _, b := range blocks {
			dec := yaml.NewDecoder(strings.NewReader(b))
			dec.KnownFields(true)
			var fc core.FactoryConfig
			if err := dec.Decode(&fc); err != nil {
				t.Errorf("%s example: %v", typ, err)
			} else if ex := fc.Executors[fc.Surfaces[fc.Surface].Executor]; ex.Type != typ {
				t.Errorf("%s example uses executor type %q", typ, ex.Type)
			}
		}
	}
	if _, err := r.NewExecutor("fx", core.ExecutorConfig{Type: "docker"}); err == nil {
		t.Error("docker without image must fail")
	}
}
