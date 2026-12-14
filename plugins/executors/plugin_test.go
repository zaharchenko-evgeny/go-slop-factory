package executors_test

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/docker"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/sandbox"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/worktree"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// strictDecode decodes an executor block into the executor's own config, rejecting unknown keys.
func strictDecode(m map[string]any, dst any) error {
	raw, err := yaml.Marshal(m)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(dst); err != nil && err != io.EOF {
		return err
	}
	return nil
}

func TestPluginRegistersAllExecutorTypes(t *testing.T) {
	r := core.NewRegistry()
	if err := r.Register(executors.Plugin()); err != nil {
		t.Fatal(err)
	}
	if got, want := runtimekit.ListExecutors(r), []string{"docker", "docker-sandbox", "pod", "worktree"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("executors = %v", got)
	}
	cases := map[string]runtimekit.Caps{
		"worktree":       {Isolation: "host", RestoreWorkspace: true},
		"docker":         {Isolation: "container", NetworkPolicy: true, ReadOnlyMount: true},
		"docker-sandbox": {Isolation: "microvm", NetworkPolicy: true, ReadOnlyMount: true},
		"pod":            {Isolation: "container"},
	}
	configs := map[string]any{"worktree": &worktree.Config{}, "docker": &docker.Config{}, "docker-sandbox": &sandbox.Config{}, "pod": &kubekit.PodConfig{}}
	for typ, want := range cases {
		e, err := runtimekit.NewExecutor(r, "fx", runtimekit.ExecutorConfig{Type: typ, Config: map[string]any{"image": "img"}})
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		if e.Caps() != want {
			t.Errorf("%s caps = %+v", typ, e.Caps())
		}
		doc, ok := core.LookupProviderDoc(r, core.DocKindExecutor, typ)
		if !ok || doc.Caps["isolation"] != want.Isolation || doc.Caps["network_policy"] != want.NetworkPolicy || doc.Caps["read_only_mount"] != want.ReadOnlyMount ||
			(doc.Caps["restore_workspace"] == true) != want.RestoreWorkspace {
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
			} else if ex := runtimekit.Config(core.Definition{Factory: fc}).Executors[fmt.Sprint(fc.Surfaces[fc.Surface].Config["executor"])]; ex.Type != typ {
				t.Errorf("%s example uses executor type %q", typ, ex.Type)
			} else if err := strictDecode(ex.Config, configs[typ]); err != nil {
				t.Errorf("%s example: %v", typ, err)
			}
		}
	}
	if _, err := runtimekit.NewExecutor(r, "fx", runtimekit.ExecutorConfig{Type: "docker"}); err == nil {
		t.Error("docker without image must fail")
	}
}
