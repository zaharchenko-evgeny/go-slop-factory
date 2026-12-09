package core_test

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestMatchFiltersDispatchesToDomainFilter(t *testing.T) {
	reg := core.NewRegistry()
	reg.RegisterDomain(core.Domain{Name: "d", Filter: func(key, want string, _ core.Event, facts core.Facts) (bool, bool) {
		if key != "owned" {
			return false, false
		}
		return facts.Task.Stage == want, true
	}})
	cw, err := core.Compile(core.Definition{Factory: core.FactoryConfig{Name: "f"}}, reg)
	if err != nil {
		t.Fatal(err)
	}
	facts := core.Facts{Task: core.TaskFacts{Stage: "s1"}}
	ev := core.Event{Data: map[string]any{"owned": "s2", "other": 7}}
	for _, tc := range []struct {
		filters map[string]string
		want    bool
	}{
		{map[string]string{"owned": "s1"}, true},  // the domain reads facts and ignores ev.Data
		{map[string]string{"owned": "s2"}, false}, // the domain's answer is final
		{map[string]string{"other": "7"}, true},   // unowned key: exact ev.Data match
		{map[string]string{"other": "8"}, false},
		{map[string]string{"missing": "x"}, false},
		{map[string]string{"missing": ""}, true}, // empty wants are skipped
	} {
		if got := core.MatchFilters(cw, tc.filters, ev, facts); got != tc.want {
			t.Errorf("MatchFilters(%v) = %v, want %v", tc.filters, got, tc.want)
		}
	}
}
