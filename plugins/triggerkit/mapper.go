package triggerkit

import (
	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// Binding says which binding of an environment led to a mapper: its tracker or its VCS.
type Binding string

const (
	ViaTracker Binding = "tracker"
	ViaVCS     Binding = "vcs"
)

// Native is a trigger in the vocabulary of a hosting surface: an event Type of a Source and the
// filters that surface understands.
type Native struct {
	Source, Type string
	Filters      map[string]string
}

// Request is one workflow event of one node, as a mapper sees it.
type Request struct {
	Event   string            // workflow event: a core kind (pr.opened) or a native event name
	Filters map[string]string // the node's filters
	Via     Binding
	Tracker trackerkit.Config // the environment's tracker (zero when none)
}

// Mapper turns one workflow event into native triggers; ok=false means "not mine".
type Mapper func(req Request) (triggers []Native, ok bool)

// MapperSlot is the registry slot of mappers, keyed by the adapter name of a tracker or a VCS.
const MapperSlot = "trigger.mapper"

// Register registers fn for the tracker or VCS adapter of that name.
func Register(r *core.Registry, adapter string, fn Mapper) {
	core.ProvideSlot(r, MapperSlot, adapter, fn)
}

// Lookup returns the mapper registered for adapter.
func Lookup(r *core.Registry, adapter string) (Mapper, bool) {
	return core.LookupSlot[Mapper](r, MapperSlot, adapter)
}

// Pick copies the filters named in allowed that are set.
func Pick(filters map[string]string, allowed ...string) map[string]string {
	out := map[string]string{}
	for _, k := range allowed {
		if v := filters[k]; v != "" {
			out[k] = v
		}
	}
	return out
}

// One returns a single native trigger; empty filters are nil.
func One(source, eventType string, filters map[string]string) []Native {
	if len(filters) == 0 {
		filters = nil
	}
	return []Native{{Source: source, Type: eventType, Filters: filters}}
}
