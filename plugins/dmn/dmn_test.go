package dmn

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func values(m map[string]any) scope {
	return func(name string) any { return normal(m[name]) }
}

func TestExpressions(t *testing.T) {
	s := values(map[string]any{"hours": 8, "price": 2.5, "team": map[string]any{"name": "core", "size": 3.0}, "tags": []any{"ui", "api"}, "due": "2026-05-01"})
	for src, want := range map[string]any{
		`hours * price + 1`:                  21.0,
		`-(hours - 10) / 2`:                  1.0,
		`team.name + "!"`:                    "core!",
		`team.size > 2 and hours <= 8`:       true,
		`hours > 100 or missing`:             nil,
		`hours > 100 and missing`:            false,
		`if hours > 4 then "big" else "low"`: "big",
		`hours in [1..8]`:                    true,
		`hours in (1..8)`:                    false,
		`hours in (1, 8)`:                    true,
		`not(hours = 8)`:                     false,
		`count(tags)`:                        2.0,
		`date("2026-04-30") < due`:           true,
		`missing + 1`:                        nil,
		`hours / 0`:                          nil,
		`[1, "a", null]`:                     []any{1.0, "a", nil},
	} {
		e, err := parseExpr(src)
		if err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		if got := e(s); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", src, got, want)
		}
	}
	for _, src := range []string{``, `1 +`, `"open`, `a b`, `sum(tags)`, `(1`, `a;b`} {
		if _, err := parseExpr(src); err == nil {
			t.Errorf("%q must not parse", src)
		}
	}
}

func TestUnaryTests(t *testing.T) {
	s := values(map[string]any{"limit": 10})
	for _, c := range []struct {
		cell string
		in   any
		want bool
	}{
		{"", nil, true}, {"-", 5.0, true}, {"-5", -5.0, true}, {"5", 5.0, true}, {"5", "5", false},
		{"< 10", 9.0, true}, {">= limit", 10.0, true}, {"< 10", nil, false}, {"< 10", "a", false},
		{"[1..5]", 5.0, true}, {"[1..5)", 5.0, false}, {"]1..5]", 1.0, false}, {"[1.5..2.5]", 2.0, true},
		{`"a", "b"`, "b", true}, {`not("a", "b")`, "c", true}, {`not("a")`, "a", false},
		{"<1, >5", 3.0, false}, {"<1, >5", 7.0, true}, {"true", true, true}, {"null", nil, true},
		{"? * 2 > limit", 6.0, true}, {"? * 2 > limit", 4.0, false}, {`["x", "y"]`, "y", true},
		{`> date("2026-01-01")`, "2026-02-01", true}, {`[date("2026-01-01")..date("2026-01-31")]`, "2026-02-01", false},
	} {
		fits, err := parseTests(c.cell)
		if err != nil {
			t.Errorf("%q: %v", c.cell, err)
			continue
		}
		if got := fits(s, c.in); got != c.want {
			t.Errorf("%q on %v = %v", c.cell, c.in, got)
		}
	}
	for _, cell := range []string{"<", "[1..", "1,,2", "not(1", `"a" "b"`} {
		if _, err := parseTests(cell); err == nil {
			t.Errorf("%q must not parse", cell)
		}
	}
}

const ns = `xmlns="https://www.omg.org/spec/DMN/20191111/MODEL/"`

// dmn is a file with one table of the input `hours`. Each rule is "test|output|output...".
func dmn(attrs string, outputs []string, rules ...string) string {
	var b strings.Builder
	b.WriteString(`<definitions ` + ns + `><decision id="d"><decisionTable ` + attrs + `><input><inputExpression><text>estimate.hours</text></inputExpression></input>`)
	for _, o := range outputs {
		b.WriteString(o)
	}
	for _, r := range rules {
		cells := strings.Split(strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(r), "|")
		b.WriteString(`<rule><inputEntry><text>` + cells[0] + `</text></inputEntry>`)
		for _, c := range cells[1:] {
			b.WriteString(`<outputEntry><text>` + c + `</text></outputEntry>`)
		}
		b.WriteString(`</rule>`)
	}
	return b.String() + `</decisionTable></decision></definitions>`
}

func TestHitPolicies(t *testing.T) {
	one, two := []string{`<output name="who"/>`}, []string{`<output name="who"/>`, `<output name="days"/>`}
	ranked := []string{`<output name="who"><outputValues><text>"board", "lead"</text></outputValues></output>`}
	for _, c := range []struct {
		name, attrs string
		outputs     []string
		rules       []string
		want        any
		err         string
	}{
		{"unique", "", one, []string{`<8|"lead"`, `>=8|"board"`}, "board", ""},
		{"unique with two", "", one, []string{`>1|"lead"`, `>2|"board"`}, nil, "the rules [1 2] match"},
		{"none", "", one, []string{`<8|"lead"`}, nil, ""},
		{"default", "", []string{`<output><defaultOutputEntry><text>"bob"</text></defaultOutputEntry></output>`}, []string{`<8|"lead"`}, "bob", ""},
		{"first", `hitPolicy="FIRST"`, two, []string{`>1|"lead"|estimate.hours / 8`, `>2|"board"|9`}, map[string]any{"who": "lead", "days": 2.0}, ""},
		{"any, the same", `hitPolicy="ANY"`, one, []string{`>1|"lead"`, `>2|"lead"`}, "lead", ""},
		{"any, different", `hitPolicy="ANY"`, one, []string{`>1|"lead"`, `>2|"board"`}, nil, "different outputs"},
		{"priority", `hitPolicy="PRIORITY"`, ranked, []string{`>1|"lead"`, `>2|"board"`}, "board", ""},
		{"output order", `hitPolicy="OUTPUT ORDER"`, ranked, []string{`>1|"lead"`, `>2|"board"`}, []any{"board", "lead"}, ""},
		{"collect", `hitPolicy="COLLECT"`, one, []string{`>1|"lead"`, `>90|"x"`, `>2|"board"`}, []any{"lead", "board"}, ""},
		{"collect nothing", `hitPolicy="COLLECT"`, one, []string{`>90|"x"`}, []any{}, ""},
		{"sum", `hitPolicy="COLLECT" aggregation="SUM"`, one, []string{`>1|2`, `>2|3`}, 5.0, ""},
		{"max", `hitPolicy="COLLECT" aggregation="MAX"`, one, []string{`>1|2`, `>2|3`}, 3.0, ""},
		{"count", `hitPolicy="COLLECT" aggregation="COUNT"`, one, []string{`>1|"a"`, `>2|"b"`}, 2.0, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := decisions{}
			if err := d.add([]byte(dmn(c.attrs, c.outputs, c.rules...))); err != nil {
				t.Fatal(err)
			}
			got, err := d.evaluate("d", values(map[string]any{"estimate": map[string]any{"hours": 16.0}}))
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("error %v, want %q", err, c.err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("%#v, %v, want %#v", got, err, c.want)
			}
		})
	}
}

func TestDecisionsReadEachOther(t *testing.T) {
	d := decisions{}
	if err := d.add([]byte(`<definitions ` + ns + `><decision id="cost" name="Cost"><variable name="cost"/><literalExpression><text>hours * 100</text></literalExpression></decision>
<decision id="ok"><informationRequirement><requiredDecision href="#cost"/></informationRequirement><literalExpression><text>cost &lt; 1000</text></literalExpression></decision></definitions>`)); err != nil {
		t.Fatal(err)
	}
	if got, err := d.evaluate("ok", values(map[string]any{"hours": 9})); err != nil || got != true {
		t.Errorf("%v, %v", got, err)
	}
}

func TestLoadNamesTheMistake(t *testing.T) {
	one := []string{`<output/>`}
	for name, c := range map[string]struct{ file, want string }{
		"no DMN":       {`<definitions xmlns="http://www.omg.org/spec/BPMN/20100524/MODEL"/>`, "not a DMN file"},
		"bad cell":     {dmn("", one, `<|1`), `rule 1: "<": a value is missing`},
		"bad policy":   {dmn(`hitPolicy="LUCKY"`, one, `1|1`), `the hit policy "LUCKY" is not known`},
		"no priority":  {dmn(`hitPolicy="PRIORITY"`, one, `1|1`), `needs the output values`},
		"cells":        {dmn("", one, `1|1|2`), `does not have a cell for each column`},
		"context":      {`<definitions ` + ns + `><decision id="d"><context/></decision></definitions>`, `only a decision table and a literal expression`},
		"unknown need": {`<definitions ` + ns + `><decision id="d"><informationRequirement><requiredDecision href="#x"/></informationRequirement><literalExpression><text>1</text></literalExpression></decision></definitions>`, `needs the unknown decision "x"`},
		"cycle":        {`<definitions ` + ns + `><decision id="d"><informationRequirement><requiredDecision href="#d"/></informationRequirement><literalExpression><text>1</text></literalExpression></decision></definitions>`, `needs itself`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "r.dmn"), []byte(c.file), 0o644); err != nil {
				t.Fatal(err)
			}
			def := core.Definition{Dir: dir}
			if err := (Format{}).Load(&def, []string{"r.dmn"}); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want %q", err, c.want)
			}
		})
	}
}
