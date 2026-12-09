package core

import "fmt"

// FilterMatcher lets a domain own node filter keys. It reports handled=false for a key it does not own.
type FilterMatcher func(key, want string, ev Event, facts Facts) (matched bool, handled bool)

// MatchFilters evaluates node filters with the domains' FilterMatchers. A key that no domain
// handles matches ev.Data[key] exactly. Empty filters always match.
func MatchFilters(wf *CompiledWorkflow, filters map[string]string, ev Event, facts Facts) bool {
	for k, want := range filters {
		if want == "" {
			continue
		}
		if !matchOneFilter(wf, k, want, ev, facts) {
			return false
		}
	}
	return true
}

func matchOneFilter(wf *CompiledWorkflow, key, want string, ev Event, facts Facts) bool {
	for _, match := range wf.FilterMatchers {
		if matched, handled := match(key, want, ev, facts); handled {
			return matched
		}
	}
	raw, ok := ev.Data[key]
	return ok && raw != nil && fmt.Sprint(raw) == want
}
