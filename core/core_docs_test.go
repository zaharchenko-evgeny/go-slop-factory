package core

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func guide(t *testing.T, topic string) string {
	t.Helper()
	ct, ok := DescribeCoreTopic(nil, topic)
	if !ok || ct.Doc == "" {
		t.Fatalf("topic %q missing", topic)
	}
	return ct.Doc
}

// stringConsts returns the string constants in file whose name starts with prefix.
func stringConsts(t *testing.T, file, prefix string) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, s := range gd.Specs {
			vs := s.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, prefix) || i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					out[n.Name], _ = strconv.Unquote(lit.Value)
				}
			}
		}
	}
	return out
}

func TestFactoryGuideCoversEveryKey(t *testing.T) {
	doc := guide(t, "factory")
	typ := reflect.TypeOf(FactoryConfig{})
	for i := range typ.NumField() {
		f := typ.Field(i)
		key := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if !f.IsExported() || key == "" || key == "-" {
			continue
		}
		if !strings.Contains(doc, "- "+key+":") {
			t.Errorf("factory guide lacks FactoryConfig.%s (- %s:)", f.Name, key)
		}
	}
}

func TestEffectsGuideCoversEveryEffect(t *testing.T) {
	doc := guide(t, "effects")
	consts := stringConsts(t, "types.go", "Effect")
	if len(consts) < 20 {
		t.Fatalf("found only %d Effect constants in types.go", len(consts))
	}
	documented := map[string]bool{}
	for _, e := range effectDocs {
		documented[e.kind] = true
	}
	for name, kind := range consts {
		if !documented[kind] {
			t.Errorf("effectDocs lacks %s (%q)", name, kind)
			continue
		}
		want := "| " + kind + " | " + resolveTarget(CompiledEffect{Kind: kind}, Facts{}, Event{}).Kind + " |"
		if !strings.Contains(doc, want) {
			t.Errorf("effects guide lacks %q", want)
		}
	}
	if len(documented) != len(effectDocs) {
		t.Error("effectDocs lists an effect twice")
	}
}

func TestEventsGuideCoversEveryEvent(t *testing.T) {
	r := NewRegistry()
	RegisterEventSource(r, "probe", func(Definition, map[string]any) (EventSource, error) { return nil, nil })
	ct, _ := DescribeCoreTopic(r, "events")
	for name, kind := range stringConsts(t, "types.go", "Event") {
		if !strings.Contains(ct.Doc, "- "+kind+":") {
			t.Errorf("events guide lacks %s (%q)", name, kind)
		}
	}
	if !strings.Contains(ct.Doc, "Registered event sources: probe") {
		t.Errorf("events guide lacks the registered source:\n%s", ct.Doc)
	}
	if !strings.Contains(guide(t, "events"), "Registered event sources: (none)") {
		t.Error("nil registry should list no event sources")
	}
}

// celNames returns the first string argument of every cel.Variable and cel.Function call in newCELEnv.
func celNames(t *testing.T) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "compiler.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "newCELEnv" {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Variable" && sel.Sel.Name != "Function") {
				return true
			}
			if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				s, _ := strconv.Unquote(lit.Value)
				names = append(names, s)
			}
			return true
		})
	}
	return names
}

func TestWorkflowGuideCoversCELEnv(t *testing.T) {
	doc := guide(t, "workflow")
	names := celNames(t)
	for _, want := range []string{"task", "pr", "run", "env", "event", "extras", "labels", "stage_age_minutes", "hasLabel", "hasPrefix"} {
		if !slices.Contains(names, want) {
			t.Errorf("newCELEnv no longer declares %q; update this test and the guide", want)
		}
	}
	for _, n := range names {
		if !strings.Contains(doc, "- "+n+":") && !strings.Contains(doc, "- "+n+"(") {
			t.Errorf("workflow guide lacks CEL name %q", n)
		}
	}
}

func TestCoreGuideExamplesCompile(t *testing.T) {
	strict := func(src string, v any) {
		t.Helper()
		dec := yaml.NewDecoder(strings.NewReader(src))
		dec.KnownFields(true)
		if err := dec.Decode(v); err != nil {
			t.Fatalf("decode: %v\n%s", err, src)
		}
	}
	fb := ExtractFencedYAML(guide(t, "factory"), "factory")
	wb := ExtractFencedYAML(guide(t, "workflow"), "workflow")
	if len(fb) != 1 || len(wb) != 1 {
		t.Fatalf("want one factory and one workflow example, got %d and %d", len(fb), len(wb))
	}
	var fc FactoryConfig
	var wc WorkflowConfig
	strict(fb[0], &fc)
	strict(wb[0], &wc)
	if _, err := Compile(Definition{Factory: fc, Workflow: wc}); err != nil {
		t.Fatalf("guide examples do not compile together: %v", err)
	}
}

func TestCoreTopicsList(t *testing.T) {
	if got := CoreTopicNames(); !reflect.DeepEqual(got, []string{"factory", "workflow", "effects", "events"}) {
		t.Fatalf("CoreTopicNames = %v", got)
	}
	for _, ct := range CoreTopics() {
		if ct.Doc != "" || ct.Summary == "" {
			t.Errorf("CoreTopics entry %+v", ct)
		}
	}
	if _, ok := DescribeCoreTopic(nil, "nope"); ok {
		t.Error("unknown topic described")
	}
}
