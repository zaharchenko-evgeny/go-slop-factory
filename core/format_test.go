package core_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

type listFormat struct{ seen *[]string }

func (listFormat) Name() string   { return "list" }
func (listFormat) Suffix() string { return ".list.yaml" }
func (f listFormat) Load(def *core.Definition, files []string) error {
	*f.seen = files
	return def.Workflow.Merge(core.WorkflowConfig{Stages: core.StagesConfig{Final: []string{"end"}}, Nodes: map[string]core.NodeSpec{"b": {Agent: "x"}}})
}

func loadFiles(t *testing.T, files map[string]string, formats ...core.WorkflowFormat) (core.Definition, error) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return core.LoadDefinition(dir, formats...)
}

func TestFormatsDescribeOneProcessTogether(t *testing.T) {
	var seen []string
	def, err := loadFiles(t, map[string]string{
		"factory.yaml": "name: f\nworkflow: [p.list.yaml, one.yaml, two.yaml]\n",
		"p.list.yaml":  "", "one.yaml": "nodes: { a: { agent: x } }\nstages: { final: [end] }\n", "two.yaml": "nodes: { c: { agent: x } }\n",
	}, listFormat{&seen})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || len(def.Workflow.Nodes) != 3 || len(def.Workflow.Stages.Final) != 1 {
		t.Fatalf("list files %v, workflow %+v", seen, def.Workflow)
	}
	for _, c := range []struct{ name, list, want string }{
		{"same node twice", "[one.yaml, twin.yaml]", `node "a" is already in another file`},
		{"unknown format", "[flow.bpmn]", "no plugin reads"},
		{"outside the definition", "[../one.yaml]", "escapes"},
	} {
		_, err := loadFiles(t, map[string]string{"factory.yaml": "name: f\nworkflow: " + c.list + "\n",
			"one.yaml": "nodes: { a: { agent: x } }\n", "twin.yaml": "nodes: { a: { agent: y } }\n"})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want %q", c.name, err, c.want)
		}
	}
}
