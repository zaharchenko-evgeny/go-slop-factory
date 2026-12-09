package github

import "github.com/zaharchenko-evgeny/go-slop-factory/core"

// events declares GitHub's own event families, which a hosting surface subscribes to as they are
// (nativeTriggerPrefixes). Filters: triggerFilters.
func events() []core.EventSpec {
	out := make([]core.EventSpec, len(nativeTriggerPrefixes))
	for i, p := range nativeTriggerPrefixes {
		out[i] = core.EventSpec{Kind: p + "*", Description: "GitHub " + p + "* webhook events, passed through to the hosting surface", Filters: triggerFilters}
	}
	return out
}
