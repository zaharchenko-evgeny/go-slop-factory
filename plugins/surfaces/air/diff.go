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
			if k == "filters" {
				if !equalStringMap(wv, h[k]) {
					return false
				}
				continue
			}
			if !subset(wv, h[k]) {
				return false
			}
		}
		// Removing all filters from a trigger must also drift against a filtered remote trigger.
		if _, hasType := w["triggerType"]; hasType {
			if _, wantFilters := w["filters"]; !wantFilters && !equalStringMap(nil, h["filters"]) {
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

func equalStringMap(a, b any) bool {
	am, _ := a.(map[string]any)
	bm, _ := b.(map[string]any)
	if len(am) == 0 && len(bm) == 0 {
		return true
	}
	return reflect.DeepEqual(am, bm)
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

// autoComparable drops prompt when it differs only by trailing newlines, which Air trims on save.
func autoComparable(want, have object) object {
	out := comparable(want)
	if wp, ok := out["prompt"].(string); ok {
		if hp, ok := have["prompt"].(string); ok && strings.TrimRight(wp, "\n") == strings.TrimRight(hp, "\n") {
			delete(out, "prompt")
		}
	}
	return out
}

// envSameRepo reports whether have already points to want's repositoryUrl.
func envSameRepo(want, have object) bool {
	raw, _ := want["repositoryUrl"].(string)
	if raw == "" {
		return true
	}
	r, err := parseRepo(raw)
	if err != nil {
		return false
	}
	org, name, _ := strings.Cut(r.FullName, "/")
	return strings.EqualFold(stringOf(have["serviceHost"]), r.Host) &&
		strings.EqualFold(stringOf(have["organization"]), org) &&
		strings.EqualFold(stringOf(have["repositoryName"]), name)
}

// envComparable normalizes Air's env-config read shape: repositoryUrl is split into lowercased
// serviceHost/organization/repositoryName, secrets move from variables into secrets, and dropping
// instanceTypeKey from the definition detects drift against a non-empty remote instanceTypeKey.
func envComparable(want, have object) object {
	out := comparable(want)
	if envSameRepo(out, have) {
		delete(out, "repositoryUrl")
	}
	if wantVars, ok := out["variables"].([]any); ok && envVarsMatch(wantVars, have) {
		delete(out, "variables")
	}
	if _, ok := out["instanceTypeKey"]; !ok && str(have, "instanceTypeKey") != "" {
		out["instanceTypeKey"] = ""
	}
	return out
}

func envVarsMatch(wantVars []any, have object) bool {
	type entry struct {
		value, desc string
		secret      bool
	}
	got := map[string]entry{}
	add := func(raw any, forceSecret bool) {
		list, _ := raw.([]any)
		for _, item := range list {
			m, _ := item.(map[string]any)
			k := stringOf(m["key"])
			if k == "" {
				continue
			}
			got[k] = entry{
				value:  stringOf(m["value"]),
				desc:   stringOf(m["description"]),
				secret: forceSecret || m["isSecret"] == true,
			}
		}
	}
	add(have["variables"], false)
	add(have["secrets"], true)
	for _, item := range wantVars {
		w, _ := item.(map[string]any)
		h, ok := got[stringOf(w["key"])]
		if !ok {
			return false
		}
		wSecret := w["isSecret"] == true
		if wSecret != h.secret {
			return false
		}
		if !wSecret && stringOf(w["value"]) != h.value {
			return false
		}
		if wd := stringOf(w["description"]); wd != "" && wd != h.desc {
			return false
		}
	}
	return true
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
	switch kind {
	case "environment":
		normalize = envComparable
	case "automation":
		normalize = autoComparable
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
