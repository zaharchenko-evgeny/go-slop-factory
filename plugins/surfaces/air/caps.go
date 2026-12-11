package air

import (
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// docCaps reports the trigger mappers whose adapter is a registered tracker or VCS.
func docCaps(r *core.Registry) map[string]any {
	adapters := append(r.ListTrackers(), vcs.ListAdapters(r)...)
	mappers := []string{}
	for _, m := range triggerkit.MapperAdapters(r) {
		if slices.Contains(adapters, m) {
			mappers = append(mappers, m)
		}
	}
	return map[string]any{"trigger_mappers": mappers}
}
