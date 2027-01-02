package dmn

import "reflect"

// test is a unary test of a decision table: whether the input value fits the cell.
type test func(s scope, v any) bool

// parseTests reads a cell: nothing or - for any value, one or more tests with commas, or not(...) of them.
func parseTests(src string) (test, error) {
	p, err := newParser(src)
	if err != nil {
		return nil, err
	}
	if p.peek().kind == 0 || p.peek().text == "-" && p.peek().kind == 'o' && p.toks[p.pos+1].kind == 0 {
		return func(scope, any) bool { return true }, nil
	}
	t, err := p.tests()
	if err == nil {
		err = p.end()
	}
	return t, err
}

func (p *parser) tests() (test, error) {
	start := p.pos
	if p.take("not") && p.take("(") {
		if t, err := p.tests(); err == nil && p.take(")") && p.atBorder() {
			return func(s scope, v any) bool { return !t(s, v) }, nil
		}
	}
	p.pos = start
	var all []test
	for {
		t, err := p.test()
		if err != nil {
			return nil, err
		}
		all = append(all, t)
		if !p.take(",") {
			break
		}
	}
	return func(s scope, v any) bool {
		for _, t := range all {
			if t(s, v) {
				return true
			}
		}
		return false
	}, nil
}

func (p *parser) atBorder() bool {
	t := p.peek()
	return t.kind == 0 || t.kind == 'o' && t.text == ")"
}

// test reads one comparison, range or value.
func (p *parser) test() (test, error) {
	for _, op := range comparisons {
		if p.take(op) {
			e, err := p.sum()
			return func(s scope, v any) bool { return compare(op, v, e(s)) == true }, err
		}
	}
	start := p.pos
	if t := p.interval(); t != nil {
		return t, nil
	}
	p.pos = start
	p.subject = false
	e, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.subject {
		return func(s scope, v any) bool {
			return e(func(name string) any {
				if name == inputName {
					return v
				}
				return s(name)
			}) == true
		}, nil
	}
	return func(s scope, v any) bool {
		want := e(s)
		if list, ok := want.([]any); ok {
			for _, item := range list {
				if equal(v, item) {
					return true
				}
			}
			return false
		}
		return equal(v, want)
	}, nil
}

// interval reads a range such as [1..5], (1..5] or ]1..5[, nil when there is none.
func (p *parser) interval() test {
	low := ">"
	switch {
	case p.take("["):
		low = ">="
	case p.take("("), p.take("]"):
	default:
		return nil
	}
	from, err := p.sum()
	if err != nil || !p.take("..") {
		return nil
	}
	to, err := p.sum()
	if err != nil {
		return nil
	}
	high := "<"
	switch {
	case p.take("]"):
		high = "<="
	case p.take(")"), p.take("["):
	default:
		return nil
	}
	return func(s scope, v any) bool {
		return compare(low, v, from(s)) == true && compare(high, v, to(s)) == true
	}
}

func equal(a, b any) bool {
	if n, ok := order(a, b); ok {
		return n == 0
	}
	return reflect.DeepEqual(a, b)
}

// compare returns nil where FEEL has no answer, such as for an order of a number and a text.
func compare(op string, a, b any) any {
	switch op {
	case "=":
		return equal(a, b)
	case "!=":
		return !equal(a, b)
	}
	n, ok := order(a, b)
	if !ok {
		return nil
	}
	switch op {
	case "<":
		return n < 0
	case "<=":
		return n <= 0
	case ">":
		return n > 0
	}
	return n >= 0
}
