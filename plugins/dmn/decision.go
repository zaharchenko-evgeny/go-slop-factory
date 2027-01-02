package dmn

import (
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The XML of a DMN file, of any version: the names of the elements are the same in all.
type file struct {
	XMLName   xml.Name
	Decisions []decisionXML `xml:"decision"`
	Models    []struct {
		Name string `xml:"name,attr"`
	} `xml:"businessKnowledgeModel"`
}

type textXML struct {
	Text     string `xml:"text"`
	Language string `xml:"expressionLanguage,attr"`
}

type decisionXML struct {
	ID       string `xml:"id,attr"`
	Name     string `xml:"name,attr"`
	Variable struct {
		Name string `xml:"name,attr"`
	} `xml:"variable"`
	Needs []struct {
		Decision *struct {
			Href string `xml:"href,attr"`
		} `xml:"requiredDecision"`
	} `xml:"informationRequirement"`
	Table   *tableXML `xml:"decisionTable"`
	Literal *textXML  `xml:"literalExpression"`
}

type tableXML struct {
	HitPolicy   string `xml:"hitPolicy,attr"`
	Aggregation string `xml:"aggregation,attr"`
	Inputs      []struct {
		Expression textXML `xml:"inputExpression"`
	} `xml:"input"`
	Outputs []struct {
		Name    string  `xml:"name,attr"`
		Values  textXML `xml:"outputValues"`
		Default textXML `xml:"defaultOutputEntry"`
	} `xml:"output"`
	Rules []struct {
		Inputs  []textXML `xml:"inputEntry"`
		Outputs []textXML `xml:"outputEntry"`
	} `xml:"rule"`
}

// decision is a decision table or a literal expression.
type decision struct {
	id, as string   // its ID, and the name under which others read its result
	needs  []string // the decisions that it reads
	value  expr     // of a literal expression
	table  *table
}

type table struct {
	policy, aggregation string
	inputs              []expr
	outputs             []output
	rules               []rule
}

type output struct {
	name     string
	priority []any // the output values, the most important one first
	fallback expr
}

type rule struct {
	tests  []test
	values []expr
}

// decisions are the decisions of a factory by ID.
type decisions map[string]*decision

// add reads the decisions of one file.
func (d decisions) add(raw []byte) error {
	var f file
	if err := xml.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("parse DMN: %w", err)
	}
	if f.XMLName.Local != "definitions" || !strings.Contains(f.XMLName.Space, "/DMN/") {
		return fmt.Errorf("not a DMN file: the root is <%s>", f.XMLName.Local)
	}
	if len(f.Models) > 0 {
		return fmt.Errorf("businessKnowledgeModel %q is not supported", f.Models[0].Name)
	}
	if len(f.Decisions) == 0 {
		return errors.New("no decision in the file")
	}
	var errs []error
	for _, x := range f.Decisions {
		if d[x.ID] != nil || x.ID == "" {
			errs = append(errs, fmt.Errorf("decision %q needs an id that no other decision has", cmp.Or(x.ID, x.Name)))
			continue
		}
		dec, err := read(x)
		if err != nil {
			errs = append(errs, fmt.Errorf("decision %q: %w", x.ID, err))
			continue
		}
		d[x.ID] = dec
	}
	return errors.Join(errs...)
}

// check finds decisions that read an unknown one or each other.
func (d decisions) check() error {
	var visit func(id string, path []string) error
	visit = func(id string, path []string) error {
		if slices.Contains(path, id) {
			return fmt.Errorf("decision %q needs itself", id)
		}
		if d[id] == nil {
			return fmt.Errorf("decision %q needs the unknown decision %q", path[len(path)-1], id)
		}
		for _, n := range d[id].needs {
			if err := visit(n, append(path, id)); err != nil {
				return err
			}
		}
		return nil
	}
	var errs []error
	for id := range d {
		errs = append(errs, visit(id, nil))
	}
	return errors.Join(errs...)
}

func read(x decisionXML) (*decision, error) {
	out := &decision{id: x.ID, as: cmp.Or(x.Variable.Name, x.Name, x.ID)}
	for _, n := range x.Needs {
		if n.Decision != nil {
			out.needs = append(out.needs, n.Decision.Href[strings.LastIndex(n.Decision.Href, "#")+1:])
		}
	}
	var err error
	switch {
	case x.Table != nil:
		out.table, err = readTable(*x.Table)
	case x.Literal != nil:
		out.value, err = readExpr(*x.Literal)
	default:
		err = errors.New("only a decision table and a literal expression are supported")
	}
	return out, err
}

func (t textXML) feel() error {
	if t.Language != "" && !strings.Contains(strings.ToLower(t.Language), "feel") {
		return fmt.Errorf("the expression language %q is not supported, write FEEL", t.Language)
	}
	return nil
}

func readExpr(t textXML) (expr, error) {
	if err := t.feel(); err != nil {
		return nil, err
	}
	return parseExpr(t.Text)
}

func readTable(x tableXML) (*table, error) {
	out := &table{policy: cmp.Or(strings.ToUpper(x.HitPolicy), "UNIQUE"), aggregation: strings.ToUpper(x.Aggregation)}
	if !slices.Contains([]string{"UNIQUE", "FIRST", "ANY", "PRIORITY", "COLLECT", "RULE ORDER", "OUTPUT ORDER"}, out.policy) {
		return nil, fmt.Errorf("the hit policy %q is not known", x.HitPolicy)
	}
	if len(x.Outputs) == 0 {
		return nil, errors.New("the table has no output")
	}
	if out.aggregation != "" && (len(x.Outputs) > 1 || !slices.Contains([]string{"SUM", "MIN", "MAX", "COUNT"}, out.aggregation)) {
		return nil, fmt.Errorf("the aggregation %q needs one output and is SUM, MIN, MAX or COUNT", x.Aggregation)
	}
	for i, in := range x.Inputs {
		e, err := readExpr(in.Expression)
		if err != nil {
			return nil, fmt.Errorf("input %d: %w", i+1, err)
		}
		out.inputs = append(out.inputs, e)
	}
	for i, o := range x.Outputs {
		col := output{name: o.Name}
		if o.Name == "" && len(x.Outputs) > 1 {
			return nil, fmt.Errorf("output %d needs a name", i+1)
		}
		if strings.TrimSpace(o.Values.Text) != "" {
			list, err := parseExpr("[" + o.Values.Text + "]")
			if err != nil {
				return nil, fmt.Errorf("the values of output %d: %w", i+1, err)
			}
			col.priority, _ = list(func(string) any { return nil }).([]any)
		}
		if strings.TrimSpace(o.Default.Text) != "" {
			var err error
			if col.fallback, err = readExpr(o.Default); err != nil {
				return nil, fmt.Errorf("the default of output %d: %w", i+1, err)
			}
		}
		out.outputs = append(out.outputs, col)
	}
	if (out.policy == "PRIORITY" || out.policy == "OUTPUT ORDER") && !slices.ContainsFunc(out.outputs, func(o output) bool { return len(o.priority) > 0 }) {
		return nil, fmt.Errorf("the hit policy %s needs the output values in their order", out.policy)
	}
	for i, r := range x.Rules {
		if len(r.Inputs) != len(x.Inputs) || len(r.Outputs) != len(x.Outputs) {
			return nil, fmt.Errorf("rule %d does not have a cell for each column", i+1)
		}
		row, err := readRule(r.Inputs, r.Outputs)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		out.rules = append(out.rules, row)
	}
	return out, nil
}

func readRule(inputs, outputs []textXML) (rule, error) {
	var out rule
	for _, c := range inputs {
		t, err := parseTests(c.Text)
		if err = errors.Join(c.feel(), err); err != nil {
			return out, err
		}
		out.tests = append(out.tests, t)
	}
	for _, c := range outputs {
		if strings.TrimSpace(c.Text) == "" {
			out.values = append(out.values, constant(nil))
			continue
		}
		e, err := readExpr(c)
		if err != nil {
			return out, err
		}
		out.values = append(out.values, e)
	}
	return out, nil
}

// evaluate makes the decision with this ID and first those that it reads.
func (d decisions) evaluate(id string, s scope) (any, error) {
	dec := d[id]
	if dec == nil {
		return nil, fmt.Errorf("unknown decision %q", id)
	}
	results := map[string]any{}
	for _, n := range dec.needs {
		v, err := d.evaluate(n, s)
		if err != nil {
			return nil, err
		}
		results[d[n].as], results[n] = v, v
	}
	inner := func(name string) any {
		if v, ok := results[name]; ok {
			return v
		}
		return s(name)
	}
	if dec.value != nil {
		return plain(dec.value(inner)), nil
	}
	v, err := dec.table.evaluate(inner)
	if err != nil {
		return nil, fmt.Errorf("decision %q: %w", id, err)
	}
	return v, nil
}
