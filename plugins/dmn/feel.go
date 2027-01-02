package dmn

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
)

// expr is a parsed FEEL expression. A value is nil, a bool, a float64, a string, a time.Time, a []any or a
// map[string]any, and nil stands for everything that has no value, as in FEEL.
type expr func(scope) any

// scope resolves a name.
type scope func(name string) any

// inputName is how a unary test calls the value that it tests.
const inputName = "?"

// parser reads the part of FEEL that decision tables are made of: literals, paths, arithmetic, comparisons,
// and, or, not, in, if, lists, ranges and dates.
type parser struct {
	src     string
	toks    []token
	pos     int
	subject bool // the expression uses ?
}

type token struct {
	kind byte // 'n' number, 's' text, 'i' name, 'o' operator, 0 end
	text string
}

func lex(src string) ([]token, error) {
	var out []token
	for i := 0; i < len(src); {
		c := src[i]
		j := i + 1
		switch {
		case strings.ContainsRune(" \t\r\n", rune(c)):
			i = j
			continue
		case c == '"':
			for j < len(src) && src[j] != '"' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(src) {
				return nil, fmt.Errorf("%q: a text has no end", src)
			}
			j++
			text, err := strconv.Unquote(src[i:j])
			if err != nil {
				return nil, fmt.Errorf("%q: %s is not a text", src, src[i:j])
			}
			out = append(out, token{'s', text})
		case isDigit(c) || c == '.' && j < len(src) && isDigit(src[j]):
			for j < len(src) && (isDigit(src[j]) || src[j] == '.' && !strings.HasPrefix(src[j:], "..") && j+1 < len(src) && isDigit(src[j+1])) {
				j++
			}
			out = append(out, token{'n', src[i:j]})
		case isLetter(c):
			for j < len(src) && (isLetter(src[j]) || isDigit(src[j])) {
				j++
			}
			out = append(out, token{'i', src[i:j]})
		default:
			for _, op := range []string{"..", "<=", ">=", "!="} {
				if strings.HasPrefix(src[i:], op) {
					j = i + len(op)
				}
			}
			if !strings.Contains("?-+*/()[]<>=,.!", string(c)) {
				return nil, fmt.Errorf("%q: %q is not supported", src, c)
			}
			out = append(out, token{'o', src[i:j]})
		}
		i = j
	}
	return append(out, token{}), nil
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isLetter(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func newParser(src string) (*parser, error) {
	toks, err := lex(src)
	return &parser{src: src, toks: toks}, err
}

func (p *parser) peek() token { return p.toks[p.pos] }

// take moves on when the next token is the operator or the word.
func (p *parser) take(text string) bool {
	t := p.peek()
	if t.kind != 's' && t.text == text && t.kind != 0 {
		p.pos++
		return true
	}
	return false
}

func (p *parser) need(text string) error {
	if !p.take(text) {
		return fmt.Errorf("%q: %q is missing", p.src, text)
	}
	return nil
}

func (p *parser) end() error {
	if t := p.peek(); t.kind != 0 {
		return fmt.Errorf("%q: %q is not expected there", p.src, t.text)
	}
	return nil
}

// parseExpr reads a whole expression.
func parseExpr(src string) (expr, error) {
	p, err := newParser(src)
	if err != nil {
		return nil, err
	}
	e, err := p.or()
	if err == nil {
		err = p.end()
	}
	return e, err
}

func (p *parser) or() (expr, error) {
	return p.chain(p.and, map[string]func(a, b any) any{"or": func(a, b any) any {
		switch {
		case a == true || b == true:
			return true
		case a == false && b == false:
			return false
		}
		return nil
	}})
}

func (p *parser) and() (expr, error) {
	return p.chain(p.comparison, map[string]func(a, b any) any{"and": func(a, b any) any {
		switch {
		case a == false || b == false:
			return false
		case a == true && b == true:
			return true
		}
		return nil
	}})
}

// chain reads next, and next again behind each of the operators, from left to right.
func (p *parser) chain(next func() (expr, error), ops map[string]func(a, b any) any) (expr, error) {
	left, err := next()
	for err == nil {
		op := ops[p.peek().text]
		if op == nil || p.peek().kind == 's' {
			return left, nil
		}
		p.pos++
		var right expr
		if right, err = next(); err == nil {
			a := left
			left = func(s scope) any { return op(a(s), right(s)) }
		}
	}
	return nil, err
}

var comparisons = []string{"=", "!=", "<=", ">=", "<", ">"}

func (p *parser) comparison() (expr, error) {
	left, err := p.sum()
	if err != nil {
		return nil, err
	}
	for _, op := range comparisons {
		if p.take(op) {
			right, err := p.sum()
			if err != nil {
				return nil, err
			}
			return func(s scope) any { return compare(op, left(s), right(s)) }, nil
		}
	}
	if p.take("in") {
		test, err := p.inTest()
		if err != nil {
			return nil, err
		}
		return func(s scope) any { return test(s, left(s)) }, nil
	}
	return left, nil
}

// inTest is what follows `in`: one test, or several in parentheses.
func (p *parser) inTest() (test, error) {
	start := p.pos
	if p.take("(") {
		if t, err := p.tests(); err == nil && p.take(")") {
			return t, nil
		}
		p.pos = start // a range such as (1..5]
	}
	return p.test()
}

func (p *parser) sum() (expr, error) {
	return p.chain(p.product, map[string]func(a, b any) any{
		"+": func(a, b any) any {
			if x, ok := a.(string); ok {
				if y, ok := b.(string); ok {
					return x + y
				}
			}
			return arithmetic(a, b, func(x, y float64) float64 { return x + y })
		},
		"-": func(a, b any) any { return arithmetic(a, b, func(x, y float64) float64 { return x - y }) },
	})
}

func (p *parser) product() (expr, error) {
	return p.chain(p.unary, map[string]func(a, b any) any{
		"*": func(a, b any) any { return arithmetic(a, b, func(x, y float64) float64 { return x * y }) },
		"/": func(a, b any) any {
			if y, ok := number(b); !ok || y == 0 {
				return nil
			}
			return arithmetic(a, b, func(x, y float64) float64 { return x / y })
		},
	})
}

func (p *parser) unary() (expr, error) {
	if !p.take("-") {
		return p.primary()
	}
	e, err := p.unary()
	return func(s scope) any {
		if n, ok := number(e(s)); ok {
			return -n
		}
		return nil
	}, err
}

func constant(v any) expr { return func(scope) any { return v } }

func (p *parser) primary() (expr, error) {
	t := p.peek()
	p.pos++
	switch {
	case t.kind == 'n':
		n, err := strconv.ParseFloat(t.text, 64)
		return constant(n), err
	case t.kind == 's':
		return constant(t.text), nil
	case t.kind == 'i':
		return p.name(t.text)
	case t.kind == 'o' && t.text == inputName:
		p.subject = true
		return p.path(func(s scope) any { return s(inputName) })
	case t.kind == 'o' && t.text == "(":
		e, err := p.or()
		if err == nil {
			err = p.need(")")
		}
		return e, err
	case t.kind == 'o' && t.text == "[":
		return p.list()
	}
	p.pos--
	return nil, fmt.Errorf("%q: a value is missing", p.src)
}

func (p *parser) name(word string) (expr, error) {
	switch word {
	case "true", "false":
		return constant(word == "true"), nil
	case "null":
		return constant(nil), nil
	case "if":
		return p.ifThenElse()
	case "date":
		if p.take("and") { // date and time("...")
			if err := p.need("time"); err != nil {
				return nil, err
			}
		}
		return p.call(func(v any) any {
			if s, ok := v.(string); ok {
				if at, err := processkit.ParseDate(s); err == nil {
					return at
				}
			}
			return nil
		})
	case "not":
		return p.call(func(v any) any {
			if b, ok := v.(bool); ok {
				return !b
			}
			return nil
		})
	case "count":
		return p.call(func(v any) any {
			if l, ok := v.([]any); ok {
				return float64(len(l))
			}
			return nil
		})
	}
	if p.peek().text == "(" && p.peek().kind == 'o' {
		return nil, fmt.Errorf("%q: the function %s is not supported", p.src, word)
	}
	return p.path(func(s scope) any { return s(word) })
}

// path reads the members behind a value.
func (p *parser) path(from expr) (expr, error) {
	for p.take(".") {
		t := p.peek()
		if t.kind != 'i' {
			return nil, fmt.Errorf("%q: a name is missing after the dot", p.src)
		}
		p.pos++
		of := from
		from = func(s scope) any {
			m, _ := of(s).(map[string]any)
			return normal(m[t.text])
		}
	}
	return from, nil
}

func (p *parser) call(f func(any) any) (expr, error) {
	if err := p.need("("); err != nil {
		return nil, err
	}
	arg, err := p.or()
	if err != nil {
		return nil, err
	}
	return func(s scope) any { return f(arg(s)) }, p.need(")")
}

func (p *parser) ifThenElse() (expr, error) {
	var parts [3]expr
	for i, word := range []string{"then", "else", ""} {
		e, err := p.or()
		if err != nil {
			return nil, err
		}
		parts[i] = e
		if word != "" {
			if err := p.need(word); err != nil {
				return nil, err
			}
		}
	}
	return func(s scope) any {
		if parts[0](s) == true {
			return parts[1](s)
		}
		return parts[2](s)
	}, nil
}

func (p *parser) list() (expr, error) {
	var items []expr
	for !p.take("]") {
		if len(items) > 0 {
			if err := p.need(","); err != nil {
				return nil, err
			}
		}
		e, err := p.or()
		if err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	return func(s scope) any {
		out := make([]any, len(items))
		for i, e := range items {
			out[i] = e(s)
		}
		return out
	}, nil
}
