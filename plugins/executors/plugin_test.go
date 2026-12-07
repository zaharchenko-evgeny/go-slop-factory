package executors_test

import (
	"reflect"
	"testing"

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
	}
	if _, err := r.NewExecutor("fx", core.ExecutorConfig{Type: "docker"}); err == nil {
		t.Error("docker without image must fail")
	}
}
