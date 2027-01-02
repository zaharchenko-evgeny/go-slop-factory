package dmn

import (
	"fmt"
	"reflect"
	"slices"
	"time"
)

// evaluate applies the hit policy to the rules that match. Without a match the result is the default of the
// outputs, else null.
func (t *table) evaluate(s scope) (any, error) {
	values := make([]any, len(t.inputs))
	for i, e := range t.inputs {
		values[i] = e(s)
	}
	var hits [][]any
	var at []int // numbers of the rules
	for i, r := range t.rules {
		if r.matches(s, values) {
			hits, at = append(hits, r.results(s)), append(at, i+1)
		}
	}
	collects := t.policy == "COLLECT" || t.policy == "RULE ORDER" || t.policy == "OUTPUT ORDER"
	if len(hits) == 0 && !collects {
		return t.fallback(s), nil
	}
	switch t.policy {
	case "UNIQUE":
		if len(hits) > 1 {
			return nil, fmt.Errorf("the rules %v match, and the hit policy UNIQUE allows one", at)
		}
	case "ANY":
		for _, h := range hits[1:] {
			if !reflect.DeepEqual(h, hits[0]) {
				return nil, fmt.Errorf("the rules %v match with different outputs, which the hit policy ANY does not allow", at)
			}
		}
	case "PRIORITY", "OUTPUT ORDER":
		slices.SortStableFunc(hits, t.byPriority)
	}
	if !collects {
		return t.result(hits[0]), nil
	}
	if t.aggregation != "" {
		return aggregate(t.aggregation, hits)
	}
	all := make([]any, len(hits))
	for i, h := range hits {
		all[i] = t.result(h)
	}
	return all, nil
}

func (r rule) matches(s scope, values []any) bool {
	for i, t := range r.tests {
		if !t(s, values[i]) {
			return false
		}
	}
	return true
}

func (r rule) results(s scope) []any {
	out := make([]any, len(r.values))
	for i, e := range r.values {
		out[i] = plain(e(s))
	}
	return out
}

func (t *table) fallback(s scope) any {
	values, found := make([]any, len(t.outputs)), false
	for i, o := range t.outputs {
		if o.fallback != nil {
			values[i], found = plain(o.fallback(s)), true
		}
	}
	if !found {
		return nil
	}
	return t.result(values)
}

// result is the value of a table with one output, else a map by the names of the outputs.
func (t *table) result(values []any) any {
	if len(values) == 1 {
		return values[0]
	}
	out := make(map[string]any, len(values))
	for i, o := range t.outputs {
		out[o.name] = values[i]
	}
	return out
}

func (t *table) byPriority(a, b []any) int {
	for i, o := range t.outputs {
		if n := rank(o.priority, a[i]) - rank(o.priority, b[i]); n != 0 {
			return n
		}
	}
	return 0
}

func rank(priority []any, v any) int {
	if i := slices.IndexFunc(priority, func(p any) bool { return equal(p, v) }); i >= 0 {
		return i
	}
	return len(priority)
}

func aggregate(how string, hits [][]any) (any, error) {
	if how == "COUNT" {
		return float64(len(hits)), nil
	}
	var out any
	for _, h := range hits {
		n, ok := h[0].(float64)
		if !ok {
			return nil, fmt.Errorf("%s needs numbers, %v is not one", how, h[0])
		}
		old, started := out.(float64)
		switch {
		case !started, how == "MIN" && n < old, how == "MAX" && n > old:
			out = n
		case how == "SUM":
			out = old + n
		}
	}
	return out, nil
}

// plain turns a value into one that a tracker can keep.
func plain(v any) any {
	switch t := v.(type) {
	case time.Time:
		return t.Format(time.RFC3339)
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = plain(x)
		}
		return out
	}
	return v
}
