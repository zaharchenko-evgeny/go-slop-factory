package selfdeliver_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/embedded"
)

var update = flag.Bool("update", false, "rewrite golden files")

type irEffect struct {
	Kind   string
	Target string
	Args   map[string]any
	Expect map[string]any
}

type irRule struct {
	ID           string
	Node         string
	On           []string
	Environments []string
	Filters      map[string]string
	When         string
	Do           []irEffect
}

type irStage struct {
	Name, Kind, OwnerNode, Timeout, Wait, Evidence, NextOnEvidence string
}

type irDump struct {
	Rules       []irRule
	Stages      []irStage
	EffectKinds []string
}

func sortedTrue(m map[string]bool) []string {
	out := []string{}
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// dumpIR renders the compiled rule IR as sorted, comparable data. Rules sort by ID.
func dumpIR(cw *core.CompiledWorkflow) irDump {
	d := irDump{Rules: []irRule{}, Stages: []irStage{}, EffectKinds: sortedTrue(cw.EffectKinds)}
	for _, r := range cw.Rules {
		ir := irRule{ID: r.ID, On: sortedTrue(r.On), Environments: sortedTrue(r.Environments),
			Filters: r.Filters, When: r.WhenSource, Do: []irEffect{}}
		for _, e := range r.Do {
			ir.Do = append(ir.Do, irEffect{Kind: e.Kind, Target: e.Target, Args: e.Args, Expect: e.Expect})
		}
		if len(ir.Do) > 0 && ir.Do[0].Kind == core.EffectRunStart {
			ir.Node, _ = ir.Do[0].Args["node"].(string)
		}
		d.Rules = append(d.Rules, ir)
	}
	sort.SliceStable(d.Rules, func(i, j int) bool { return d.Rules[i].ID < d.Rules[j].ID })
	for _, s := range cw.Stages {
		d.Stages = append(d.Stages, irStage{Name: s.Name, Kind: string(s.Kind), OwnerNode: s.OwnerNode,
			Timeout: s.Timeout.String(), Wait: s.WaitSource, Evidence: s.EvidenceSource, NextOnEvidence: s.NextOnEvidence})
	}
	sort.Slice(d.Stages, func(i, j int) bool { return d.Stages[i].Name < d.Stages[j].Name })
	return d
}

func compileDir(t *testing.T, dir string) []byte {
	t.Helper()
	def, err := core.LoadDefinition(dir)
	if err != nil {
		t.Fatalf("LoadDefinition(%s): %v", dir, err)
	}
	cw, err := core.Compile(def, newRegistry(t))
	if err != nil {
		t.Fatalf("Compile(%s): %v", dir, err)
	}
	b, err := json.MarshalIndent(dumpIR(cw), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func checkGolden(t *testing.T, path string, got []byte) {
	t.Helper()
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update): %v", err)
	}
	if !bytes.Equal(want, got) {
		t.Errorf("%s differs from compiled output; run `go test ./factory -run %s -update` if the change is intended", path, t.Name())
	}
}

func TestCompiledIRGolden(t *testing.T) {
	cases := map[string]func(t *testing.T) string{
		"factory":        func(*testing.T) string { return "." },
		"kitchensink":    func(*testing.T) string { return "testdata/kitchensink" },
		"tpl-minimal":    func(t *testing.T) string { return scaffold(t, "minimal") },
		"tpl-multi-repo": func(t *testing.T) string { return scaffold(t, "multi-repo") },
	}
	for name, dir := range cases {
		t.Run(name, func(t *testing.T) {
			d := dir(t)
			first := compileDir(t, d)
			for i := 0; i < 2; i++ {
				if !bytes.Equal(first, compileDir(t, d)) {
					t.Fatal("compiled IR dump is not deterministic")
				}
			}
			checkGolden(t, filepath.Join("testdata", "ir_"+name+".golden.json"), first)
		})
	}
}

func scaffold(t *testing.T, tpl string) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := embedded.InitTemplate(tpl, dir, "golden-"+tpl, "github", "local"); err != nil {
		t.Fatalf("InitTemplate(%s): %v", tpl, err)
	}
	return dir
}
