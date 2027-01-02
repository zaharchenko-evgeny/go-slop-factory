package dmn

import (
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
)

func number(v any) (float64, bool) { n, ok := v.(float64); return n, ok }

func arithmetic(a, b any, op func(x, y float64) float64) any {
	x, ok := number(a)
	y, ok2 := number(b)
	if !ok || !ok2 {
		return nil
	}
	return op(x, y)
}

// normal turns a value of the tracker or of YAML into one of the types of expr.
func normal(v any) any {
	switch t := v.(type) {
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case []string:
		out := make([]any, len(t))
		for i, s := range t {
			out[i] = s
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(t))
		for k, s := range t {
			out[k] = s
		}
		return out
	}
	return v
}

// order compares two values of one type. A date compares with a text that is one.
func order(a, b any) (int, bool) {
	a, b = sameDate(a, b), sameDate(b, a)
	switch x := a.(type) {
	case float64:
		if y, ok := b.(float64); ok {
			return sign(x < y, x > y), true
		}
	case string:
		if y, ok := b.(string); ok {
			return strings.Compare(x, y), true
		}
	case time.Time:
		if y, ok := b.(time.Time); ok {
			return x.Compare(y), true
		}
	}
	return 0, false
}

func sameDate(v, other any) any {
	if _, ok := other.(time.Time); ok {
		if s, ok := v.(string); ok {
			if at, err := processkit.ParseDate(s); err == nil {
				return at
			}
		}
	}
	return v
}

func sign(less, more bool) int {
	switch {
	case less:
		return -1
	case more:
		return 1
	}
	return 0
}
