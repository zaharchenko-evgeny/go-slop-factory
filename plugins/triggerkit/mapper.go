package triggerkit

import (
	"slices"
	"strings"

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
	// Stages and Labels are positive task.stage / hasLabel / event.label values extracted from the
	// node's `when` guard when a surface narrows stage.changed / label.added subscriptions.
	Stages []string
	Labels []string
	// Scope narrows tracker subscriptions to the environment's scope fields (e.g. YouTrack Subsystem).
	Scope map[string]string
	// Via and Adapter say which binding of the environment (its tracker or its VCS, and the adapter
	// name) led to the mapper; both are empty for a mapper registered for a whole domain.
	Via     Binding
	Adapter string
	Tracker trackerkit.Config // the environment's tracker (zero when none)
}

// Mapper turns one workflow event into native triggers; ok=false means "not mine".
type Mapper func(req Request) (triggers []Native, ok bool)

// MapperSlot is the registry slot of mappers. A mapper is keyed by the domain that owns the event
// kinds it maps (core.DomainCore for the kernel's kinds) and optionally by the tracker or VCS
// adapter it serves: a plugin that declares an event kind registers its own mapper, and a tracker
// or VCS adapter registers one for the kinds of the domains it knows how to host.
const MapperSlot = "trigger.mapper"

func slotKey(domain, adapter string) string { return domain + "/" + adapter }

// Register registers fn for the kinds owned by domain; a non-empty adapter limits it to
// environments whose tracker or VCS uses that adapter.
func Register(r *core.Registry, domain, adapter string, fn Mapper) {
	core.ProvideSlot(r, MapperSlot, slotKey(domain, adapter), fn)
}

// Lookup returns the mapper registered for domain and adapter.
func Lookup(r *core.Registry, domain, adapter string) (Mapper, bool) {
	return core.LookupSlot[Mapper](r, MapperSlot, slotKey(domain, adapter))
}

// Bound is the adapter that one binding of an environment uses.
type Bound struct {
	Via     Binding
	Adapter string
}

// Map translates req.Event, a kind owned by domain, with the first mapper that takes it: the
// mapper of an environment binding's adapter (in the order of bound), then the domain's own.
func Map(r *core.Registry, domain string, req Request, bound ...Bound) ([]Native, bool) {
	for _, b := range bound {
		if b.Adapter == "" {
			continue
		}
		fn, ok := Lookup(r, domain, b.Adapter)
		if !ok {
			continue
		}
		bound := req
		bound.Via, bound.Adapter = b.Via, b.Adapter
		if trigs, ok := fn(bound); ok {
			return trigs, true
		}
	}
	if fn, ok := Lookup(r, domain, ""); ok {
		return fn(req)
	}
	return nil, false
}

// MapperAdapters lists the tracker and VCS adapters that have a mapper registered.
func MapperAdapters(r *core.Registry) []string {
	var out []string
	for _, key := range core.ListSlot(r, MapperSlot) {
		if _, adapter, _ := strings.Cut(key, "/"); adapter != "" && !slices.Contains(out, adapter) {
			out = append(out, adapter)
		}
	}
	return out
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
