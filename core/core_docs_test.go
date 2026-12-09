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

	"cel.dev/cel-go/cel"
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
	if !strings.Contains(doc, "kinds:") {
		t.Error("factory guide should document effects.<name>.kinds")
	}
	if !strings.Contains(doc, "(none registered)") {
		t.Error("nil registry should list no plugin sections")
	}
	ct, _ := DescribeCoreTopic(docRegistry(), "factory")
	for _, want := range []string{"- logs: domain doc", "- vcs: domain doc"} {
		if !strings.Contains(ct.Doc, want) {
			t.Errorf("factory guide lacks %q", want)
		}
	}
}

// docRegistry stands in for the tracker and VCS kits, which core cannot import.
func docRegistry() *Registry {
	r := NewRegistry()
	r.RegisterDomain(Domain{
		Name:                "doc",
		Events:              []EventSpec{{Kind: "pr.merged"}},
		Sections:            []string{"logs", "vcs", "models", "defaults", "skills", "mcps", "tools", "roles", "agents", "executors"},
		NodeKeys:            []string{"output", "results_branch_prefix"},
		FactNamespaces:      []string{"pr"},
		PreconditionAliases: map[string]string{"head": "pr.head"},
		Effects: []EffectSpec{
			{Kind: "merge", DefaultTarget: "pr", CommitLast: true},
			{Kind: "notify", DefaultTarget: "task", Optional: true},
			{Kind: "blocker.park", DefaultTarget: "task"},
		},
		CELOptions: []cel.EnvOption{
			cel.Variable("labels", cel.ListType(cel.StringType)),
			cel.Function("hasLabel", cel.Overload("hasLabel_list_string",
				[]*cel.Type{cel.ListType(cel.StringType), cel.StringType}, cel.BoolType)),
		},
	})
	return r
}

func TestEffectsGuideCoversEveryEffect(t *testing.T) {
	consts := stringConsts(t, "types.go", "Effect")
	if len(consts) != len(engineEffectDocs) {
		t.Fatalf("types.go has %d Effect constants, engineEffectDocs %d", len(consts), len(engineEffectDocs))
	}
	r := docRegistry()
	for _, reg := range []*Registry{nil, r} {
		ct, _ := DescribeCoreTopic(reg, "effects")
		var specs map[string]EffectSpec
		if reg != nil {
			specs = reg.effectSpecs()
		}
		for name, kind := range consts {
			want := "| " + kind + " | " + resolveTarget(&CompiledWorkflow{EffectSpecs: specs}, CompiledEffect{Kind: kind}, Facts{}, Event{}).Kind + " |"
			if !strings.Contains(ct.Doc, want) {
				t.Errorf("effects guide lacks %s %q", name, want)
			}
		}
	}
	ct, _ := DescribeCoreTopic(r, "effects")
	for _, want := range []string{"| merge | pr | commit-last |", "| notify | task | optional |", "| blocker.park | task |  |", "- head: pr.head"} {
		if !strings.Contains(ct.Doc, want) {
			t.Errorf("effects guide lacks %q:\n%s", want, ct.Doc)
		}
	}
	if !strings.Contains(guide(t, "effects"), "(none registered)") {
		t.Error("nil registry should list no plugin effects")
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
	f, err := parser.ParseFile(token.NewFileSet(), "cel.go", nil, 0)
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
	for _, want := range []string{"task", "run", "env", "event", "extras", "stage_age_minutes"} {
		if !slices.Contains(names, want) {
			t.Errorf("newCELEnv no longer declares %q; update this test and the guide", want)
		}
	}
	for _, n := range names {
		if !strings.Contains(doc, "- "+n+":") && !strings.Contains(doc, "- "+n+"(") {
			t.Errorf("workflow guide lacks CEL name %q", n)
		}
	}
	if _, err := newCELEnv(nil); err != nil {
		t.Fatalf("newCELEnv(nil): %v", err)
	}
	ct, _ := DescribeCoreTopic(docRegistry(), "workflow")
	for _, want := range []string{"- pr: plugin fact namespace", "- labels: plugin variable", "- hasLabel(...): plugin function"} {
		if !strings.Contains(ct.Doc, want) {
			t.Errorf("workflow guide lacks %q", want)
		}
	}
	if strings.Contains(doc, "plugin") && strings.Contains(doc, "- pr:") {
		t.Error("nil registry should list no plugin CEL names")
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
	r := docRegistry()
	fb := ExtractFencedYAML(guide(t, "factory"), "factory")
	wt, _ := DescribeCoreTopic(r, "workflow")
	wb := ExtractFencedYAML(wt.Doc, "workflow")
	if len(fb) != 1 || len(wb) != 1 {
		t.Fatalf("want one factory and one workflow example, got %d and %d", len(fb), len(wb))
	}
	var fc FactoryConfig
	var wc WorkflowConfig
	strict(fb[0], &fc)
	strict(wb[0], &wc)
	if _, err := Compile(Definition{Factory: fc, Workflow: wc}, r); err != nil {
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
