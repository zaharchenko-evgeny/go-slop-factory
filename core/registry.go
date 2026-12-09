package core

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"cel.dev/cel-go/cel"
)

// Domain is everything one domain kit (for example plugins/vcs or plugins/trackerkit) contributes
// to Compile, Decide, ValidateAgainstRegistry and NewEngine. Register it with RegisterDomain.
type Domain struct {
	// Name identifies the domain; NewEngine attaches the Extension's runtime under this name.
	Name    string
	Effects []EffectSpec
	// TargetResolvers is keyed by target kind (e.g. "pr").
	TargetResolvers map[string]TargetResolver
	// PreconditionAliases maps a short Expect key (e.g. "head") to a dotted fact path (e.g. "pr.head").
	PreconditionAliases map[string]string
	// FactNamespaces are top-level CEL variables filled by the domain's FactProvider (e.g. "pr").
	FactNamespaces []string
	CELOptions     []cel.EnvOption
	CELVars        CELVarProvider
	Reconcile      ReconcileHook
	Validate       ValidateHook
	// ProbeKinds are event kinds surfaces probe to discover next work.
	ProbeKinds []string
	// WaitWakeEvents are emitted when a waiting stage's wait condition becomes true.
	WaitWakeEvents []string
	// RunKey appends a domain token (e.g. PR head SHA) to run.start natural idempotency keys.
	RunKey RunKeyFunc
	// Filter matches the node filter keys the domain owns (e.g. "label", "review_state").
	Filter FilterMatcher
	// Rules are pure flat rules contributed by the domain (e.g. handling domain-owned events).
	Rules     []RawRule
	Extension EngineExtensionFactory
	// Sections are the top-level factory.yaml keys the domain owns. Compile rejects any other key
	// that core does not type itself.
	Sections []string
	// NodeKeys are the workflow node keys the domain owns; read them with NodeSpec.Decode.
	NodeKeys []string
	// Node runs once per node at Compile: it validates the node's domain keys and returns the start
	// triggers, run.start args and manual flag the domain contributes.
	Node NodeHook
}

// Provider kinds: the keys of registryState.providers.
const (
	kindPlugin   = "plugin"
	kindTracker  = "tracker"
	kindSurface  = "surface"
	kindExecutor = "executor"
	kindAgent    = "agent"
	kindEffect   = "effect handler"
	kindJournal  = "journal"
	kindObserver = "observer"
	kindRunStats = "run_stats"
	kindSlot     = "slot " // followed by the slot name
)

// registryState is everything Register can roll back.
type registryState struct {
	// providers maps a kind to its entries by name; the entry types are fixed per kind.
	providers map[string]map[string]any
	domains   map[string]Domain
}

func (s registryState) clone() registryState {
	out := registryState{providers: make(map[string]map[string]any, len(s.providers)), domains: maps.Clone(s.domains)}
	for kind, entries := range s.providers {
		out.providers[kind] = maps.Clone(entries)
	}
	return out
}

// Registry holds all registered pluggable providers, domains, and typed slots.
//
// Every name is registered once. A duplicate or empty name is recorded as a conflict, and
// Register returns it as an error for the plugin that caused it; the first registration stays.
// A conflicting registration made outside Register panics.
type Registry struct {
	regMu sync.Mutex // serializes Register so conflicts belong to one plugin

	mu          sync.RWMutex
	registering bool
	conflicts   []string
	registryState
}

// NewRegistry creates an empty plugin registry.
func NewRegistry() *Registry {
	r := &Registry{}
	r.initLocked()
	return r
}

func (r *Registry) initLocked() {
	if r.providers == nil {
		r.providers = map[string]map[string]any{}
	}
	if r.domains == nil {
		r.domains = map[string]Domain{}
	}
}

// Register installs a Plugin by invoking its Register method. It fails when the plugin name is
// empty or taken, when the plugin's Register fails, or when the plugin registered a duplicate or
// empty name. On any failure or panic, nothing from p remains in r.
func (r *Registry) Register(p Plugin) (retErr error) {
	if p == nil {
		return errors.New("plugin is nil")
	}
	name := p.Name()
	if name == "" {
		return errors.New("plugin name is empty")
	}
	r.regMu.Lock()
	defer r.regMu.Unlock()

	r.mu.Lock()
	r.initLocked()
	if _, exists := r.providers[kindPlugin][name]; exists {
		r.mu.Unlock()
		return fmt.Errorf("plugin %q already registered", name)
	}
	snapshot := r.registryState.clone()
	r.bucket(kindPlugin)[name] = p
	r.registering, r.conflicts = true, nil
	r.mu.Unlock()

	committed := false
	defer func() {
		if committed {
			return
		}
		r.mu.Lock()
		r.registryState = snapshot
		r.registering, r.conflicts = false, nil
		r.mu.Unlock()
	}()

	err := p.Register(r)

	r.mu.Lock()
	conflicts := append([]string(nil), r.conflicts...)
	r.registering, r.conflicts = false, nil
	r.mu.Unlock()

	if err == nil && len(conflicts) > 0 {
		err = errors.New(strings.Join(conflicts, "; "))
	}
	if err != nil {
		return fmt.Errorf("register plugin %q: %w", name, err)
	}
	committed = true
	return nil
}

// conflict records a registration conflict; r.mu must be held.
func (r *Registry) conflict(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if !r.registering {
		panic("core.Registry: " + msg)
	}
	r.conflicts = append(r.conflicts, msg)
}

// bucket returns the entries of kind, creating them; r.mu must be held.
func (r *Registry) bucket(kind string) map[string]any {
	r.initLocked()
	if r.providers[kind] == nil {
		r.providers[kind] = map[string]any{}
	}
	return r.providers[kind]
}

// put stores v under name in kind unless the name is empty or taken.
func (r *Registry) put(kind, name string, v any) {
	what := kind
	if strings.HasPrefix(kind, kindSlot) {
		what += " entry"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if name == "" {
		r.conflict("%s with empty name", what)
		return
	}
	entries := r.bucket(kind)
	if _, ok := entries[name]; ok {
		r.conflict("%s %q already registered", what, name)
		return
	}
	entries[name] = v
}

// get returns the entry of kind under name when it has type V.
func get[V any](r *Registry, kind, name string) (V, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.providers[kind][name].(V)
	return v, ok
}

func (r *Registry) has(kind, name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.providers[kind][name]
	return ok
}

func (r *Registry) list(kind string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return keysOf(r.providers[kind])
}

// ProvideSlot registers a typed provider for a plugin-declared slot (for example,
// plugins/notifications declares "notifications.channel" and plugins/slack provides "slack").
func ProvideSlot[T any](r *Registry, slot, name string, provider T) {
	if slot == "" {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.conflict("slot with empty name")
		return
	}
	r.put(kindSlot+slot, name, any(provider))
}

// LookupSlot retrieves a typed provider registered under slot and name.
func LookupSlot[T any](r *Registry, slot, name string) (T, bool) {
	return get[T](r, kindSlot+slot, name)
}

// ListSlot returns the sorted names of all providers registered for a slot.
func ListSlot(r *Registry, slot string) []string { return r.list(kindSlot + slot) }

func (r *Registry) RegisterTracker(adapter string, fn TrackerFactory) {
	r.put(kindTracker, adapter, fn)
}
func (r *Registry) RegisterSurface(kind string, fn SurfaceFactory)   { r.put(kindSurface, kind, fn) }
func (r *Registry) RegisterExecutor(kind string, fn ExecutorFactory) { r.put(kindExecutor, kind, fn) }

func (r *Registry) RegisterAgent(a Agent) {
	if a == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.conflict("agent is nil")
		return
	}
	r.put(kindAgent, a.Name(), a)
}

func (r *Registry) RegisterEffectHandler(name string, fn EffectHandlerFactory) {
	r.put(kindEffect, name, fn)
}

// RegisterJournal registers a journal plugin under name.
func (r *Registry) RegisterJournal(name string, fn JournalFactory) { r.put(kindJournal, name, fn) }

// RegisterObserver registers an observer plugin under adapter.
func (r *Registry) RegisterObserver(adapter string, fn ObserverFactory) {
	r.put(kindObserver, adapter, fn)
}

// RegisterRunStats registers a run_stats provider under adapter.
func (r *Registry) RegisterRunStats(adapter string, fn RunStatsFactory) {
	r.put(kindRunStats, adapter, fn)
}

// lookup finds the factory of kind under key; noun names the key in the error for an unknown one.
func lookup[F any](r *Registry, kind, noun, key string) (F, error) {
	fn, ok := get[F](r, kind, key)
	if !ok {
		return fn, fmt.Errorf("unknown %s %q (registered: %v)", noun, key, r.list(kind))
	}
	return fn, nil
}

// NewJournal opens the journal plugin registered under name.
func (r *Registry) NewJournal(name string, cfg JournalConfig) (Journal, error) {
	fn, err := lookup[JournalFactory](r, kindJournal, "journal", name)
	if err != nil {
		return nil, err
	}
	return fn(name, cfg)
}

func (r *Registry) NewTracker(name string, cfg ProviderConfig) (Tracker, error) {
	fn, err := lookup[TrackerFactory](r, kindTracker, "tracker adapter", cfg.Adapter)
	if err != nil {
		return nil, err
	}
	return fn(name, cfg)
}

func (r *Registry) NewSurface(name string, cfg SurfaceConfig) (Surface, error) {
	fn, err := lookup[SurfaceFactory](r, kindSurface, "surface type", cfg.Type)
	if err != nil {
		return nil, err
	}
	return fn(name, cfg, r)
}

func (r *Registry) NewExecutor(name string, cfg ExecutorConfig) (Executor, error) {
	fn, err := lookup[ExecutorFactory](r, kindExecutor, "executor type", cfg.Type)
	if err != nil {
		return nil, err
	}
	return fn(name, cfg)
}

func (r *Registry) Agent(name string) (Agent, bool) { return get[Agent](r, kindAgent, name) }

func (r *Registry) NewEffectHandler(name string, cfg map[string]any) (EffectHandler, error) {
	fn, err := lookup[EffectHandlerFactory](r, kindEffect, "effect handler", name)
	if err != nil {
		return nil, err
	}
	return fn(name, cfg)
}

func (r *Registry) NewObserver(name, adapter string, cfg map[string]any) (Observer, error) {
	if adapter == "" {
		adapter = name
	}
	fn, err := lookup[ObserverFactory](r, kindObserver, "observer adapter", adapter)
	if err != nil {
		return nil, err
	}
	return fn(name, cfg)
}

func (r *Registry) NewRunStats(name string, cfg RunStatsConfig) (RunStatsProvider, error) {
	fn, err := lookup[RunStatsFactory](r, kindRunStats, "run_stats provider", name)
	if err != nil {
		return nil, err
	}
	return fn(name, cfg)
}

func (r *Registry) HasJournal(name string) bool       { return r.has(kindJournal, name) }
func (r *Registry) HasTracker(adapter string) bool    { return r.has(kindTracker, adapter) }
func (r *Registry) HasSurface(kind string) bool       { return r.has(kindSurface, kind) }
func (r *Registry) HasExecutor(kind string) bool      { return r.has(kindExecutor, kind) }
func (r *Registry) HasEffectHandler(name string) bool { return r.has(kindEffect, name) }
func (r *Registry) HasObserver(adapter string) bool   { return r.has(kindObserver, adapter) }
func (r *Registry) HasRunStats(adapter string) bool   { return r.has(kindRunStats, adapter) }

func (r *Registry) ListTrackers() []string       { return r.list(kindTracker) }
func (r *Registry) ListSurfaces() []string       { return r.list(kindSurface) }
func (r *Registry) ListExecutors() []string      { return r.list(kindExecutor) }
func (r *Registry) ListAgents() []string         { return r.list(kindAgent) }
func (r *Registry) ListEffectHandlers() []string { return r.list(kindEffect) }
func (r *Registry) ListJournals() []string       { return r.list(kindJournal) }
func (r *Registry) ListObservers() []string      { return r.list(kindObserver) }
func (r *Registry) ListRunStats() []string       { return r.list(kindRunStats) }
func (r *Registry) ListPlugins() []string        { return r.list(kindPlugin) }

// keysOf returns the sorted keys of m, never nil: `factory plugins --json` prints nil as null.
func keysOf[V any](m map[string]V) []string {
	return append([]string{}, slices.Sorted(maps.Keys(m))...)
}
