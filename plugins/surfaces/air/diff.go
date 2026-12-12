package air

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// ---- diffing against what Air returns ----

// subset reports whether every field of want is present and equal in have. Air adds ids, timestamps
// and defaults of its own, so only the fields the factory sets are compared.
// shortcut: a field dropped from the definition is not detected as a change; it clears on the next real update.
func subset(want, have any) bool {
	switch w := want.(type) {
	case nil:
		return true
	case map[string]any:
		h, _ := have.(map[string]any)
		for k, wv := range w {
			if !subset(wv, h[k]) {
				return false
			}
		}
		return true
	case []any:
		h, _ := have.([]any)
		if len(w) != len(h) {
			return false
		}
		for i := range w {
			if !subset(w[i], h[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(want, have)
}

// comparable drops what Air never echoes back: the request id and secret values (masked on read).
func comparable(want object) object {
	out := core.CloneMap(want)
	delete(out, "id")
	if vars, ok := out["variables"].([]any); ok {
		masked := make([]any, len(vars))
		for i, v := range vars {
			m := core.CloneMap(v.(map[string]any))
			if m["isSecret"] == true {
				delete(m, "value")
			}
			masked[i] = m
		}
		out["variables"] = masked
	}
	return out
}

// envComparable drops repositoryUrl when Air's read fields already name the repo it holds: Air omits
// repositoryUrl and returns serviceHost, organization and repositoryName instead.
func envComparable(want, have object) object {
	out := comparable(want)
	if raw, _ := out["repositoryUrl"].(string); raw != "" {
		if r, err := parseRepo(raw); err == nil {
			org, name, _ := strings.Cut(r.FullName, "/")
			if stringOf(have["serviceHost"]) == r.Host && stringOf(have["organization"]) == org && stringOf(have["repositoryName"]) == name {
				delete(out, "repositoryUrl")
			}
		}
	}
	return out
}

func changedKeys(want, have object) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if !subset(want[k], have[k]) {
			out = append(out, k)
		}
	}
	return "changed: " + strings.Join(out, ", ")
}

func diffItems(kind string, want, have map[string]object) []core.PlanItem {
	normalize := func(want, _ object) object { return comparable(want) }
	if kind == "environment" {
		normalize = envComparable
	}
	names := map[string]bool{}
	for n := range want {
		names[n] = true
	}
	for n := range have {
		names[n] = true
	}
	var items []core.PlanItem
	for _, n := range slices.Sorted(maps.Keys(names)) {
		w, wok := want[n]
		h, hok := have[n]
		switch {
		case wok && !hok:
			items = append(items, core.PlanItem{Action: "create", Kind: kind, Name: n})
		case !wok:
			items = append(items, core.PlanItem{Action: "delete", Kind: kind, Name: n})
		case !subset(normalize(w, h), h):
			items = append(items, core.PlanItem{Action: "update", Kind: kind, Name: n, Detail: changedKeys(normalize(w, h), h)})
		default:
			items = append(items, core.PlanItem{Action: "noop", Kind: kind, Name: n})
		}
	}
	return items
}
