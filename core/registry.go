package core

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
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
	plugins     map[string]Plugin
	trackers    map[string]TrackerFactory
	surfaces    map[string]SurfaceFactory
	execs       map[string]ExecutorFactory
	agents      map[string]Agent
	effects     map[string]EffectHandlerFactory
	journals    map[string]JournalFactory
	observers   map[string]ObserverFactory
	runStats    map[string]RunStatsFactory
	slots       map[string]map[string]any
	domains     map[string]Domain
}

// NewRegistry creates an empty plugin registry.
func NewRegistry() *Registry {
	r := &Registry{}
	r.initLocked()
	return r
}

func (r *Registry) initLocked() {
	if r.plugins == nil {
		r.plugins = map[string]Plugin{}
	}
	if r.trackers == nil {
		r.trackers = map[string]TrackerFactory{}
	}
	if r.surfaces == nil {
		r.surfaces = map[string]SurfaceFactory{}
	}
	if r.execs == nil {
		r.execs = map[string]ExecutorFactory{}
	}
	if r.agents == nil {
		r.agents = map[string]Agent{}
	}
	if r.effects == nil {
		r.effects = map[string]EffectHandlerFactory{}
	}
	if r.journals == nil {
		r.journals = map[string]JournalFactory{}
	}
	if r.observers == nil {
		r.observers = map[string]ObserverFactory{}
	}
	if r.runStats == nil {
		r.runStats = map[string]RunStatsFactory{}
	}
	if r.slots == nil {
		r.slots = map[string]map[string]any{}
	}
	if r.domains == nil {
		r.domains = map[string]Domain{}
	}
}

func (r *Registry) snapshotLocked() (plugins map[string]Plugin, trackers map[string]TrackerFactory, surfaces map[string]SurfaceFactory, execs map[string]ExecutorFactory, agents map[string]Agent, effects map[string]EffectHandlerFactory, journals map[string]JournalFactory, observers map[string]ObserverFactory, runStats map[string]RunStatsFactory, slots map[string]map[string]any, domains map[string]Domain) {
	slots = make(map[string]map[string]any, len(r.slots))
	for k, v := range r.slots {
		slots[k] = maps.Clone(v)
	}
	return maps.Clone(r.plugins),
		maps.Clone(r.trackers),
		maps.Clone(r.surfaces),
		maps.Clone(r.execs),
		maps.Clone(r.agents),
		maps.Clone(r.effects),
		maps.Clone(r.journals),
		maps.Clone(r.observers),
		maps.Clone(r.runStats),
		slots,
		maps.Clone(r.domains)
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
	if _, exists := r.plugins[name]; exists {
		r.mu.Unlock()
		return fmt.Errorf("plugin %q already registered", name)
	}
	plugins, trackers, surfaces, execs, agents, effects, journals, observers, runStats, slots, domains := r.snapshotLocked()
	r.plugins[name] = p
	r.registering, r.conflicts = true, nil
	r.mu.Unlock()

	committed := false
	defer func() {
		if committed {
			return
		}
		r.mu.Lock()
		r.plugins = plugins
		r.trackers = trackers
		r.surfaces = surfaces
		r.execs = execs
		r.agents = agents
		r.effects = effects
		r.journals = journals
		r.observers = observers
		r.runStats = runStats
		r.slots = slots
		r.domains = domains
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

// put stores v under name in m unless the name is empty or taken; r.mu must be held.
func put[V any](r *Registry, m map[string]V, what, name string, v V) {
	if name == "" {
		r.conflict("%s with empty name", what)
		return
	}
	if _, ok := m[name]; ok {
		r.conflict("%s %q already registered", what, name)
		return
	}
	m[name] = v
}

// ProvideSlot registers a typed provider for a plugin-declared slot (for example,
// plugins/notifications declares "notifications.channel" and plugins/slack provides "slack").
func ProvideSlot[T any](r *Registry, slot, name string, provider T) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	if slot == "" {
		r.conflict("slot with empty name")
		return
	}
	if r.slots[slot] == nil {
		r.slots[slot] = map[string]any{}
	}
	put(r, r.slots[slot], "slot "+slot+" entry", name, any(provider))
}

// LookupSlot retrieves a typed provider registered under slot and name.
func LookupSlot[T any](r *Registry, slot, name string) (T, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	typed, ok := r.slots[slot][name].(T)
	return typed, ok
}

// ListSlot returns the sorted names of all providers registered for a slot.
func ListSlot(r *Registry, slot string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return keysOf(r.slots[slot])
}

func (r *Registry) RegisterTracker(adapter string, fn TrackerFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	put(r, r.trackers, "tracker", adapter, fn)
}

func (r *Registry) RegisterSurface(kind string, fn SurfaceFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	put(r, r.surfaces, "surface", kind, fn)
}

func (r *Registry) RegisterExecutor(kind string, fn ExecutorFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	put(r, r.execs, "executor", kind, fn)
}

func (r *Registry) RegisterAgent(a Agent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	if a == nil {
		r.conflict("agent is nil")
		return
	}
	put(r, r.agents, "agent", a.Name(), a)
}

func (r *Registry) RegisterEffectHandler(name string, fn EffectHandlerFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	put(r, r.effects, "effect handler", name, fn)
}

// RegisterJournal registers a journal plugin under name.
func (r *Registry) RegisterJournal(name string, fn JournalFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	put(r, r.journals, "journal", name, fn)
}

// RegisterObserver registers an observer plugin under adapter.
func (r *Registry) RegisterObserver(adapter string, fn ObserverFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	put(r, r.observers, "observer", adapter, fn)
}

// RegisterRunStats registers a run_stats provider under adapter.
func (r *Registry) RegisterRunStats(adapter string, fn RunStatsFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	put(r, r.runStats, "run_stats", adapter, fn)
}

// RegisterDomain registers a domain kit. Its name, effect kinds, target kinds, precondition
// aliases and fact namespaces must be non-empty and unique across all domains; on a conflict
// nothing of d is registered. Domains are read in name order, so registration order never matters.
func (r *Registry) RegisterDomain(d Domain) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.initLocked()
	if d.Name == "" {
		r.conflict("domain with empty name")
		return
	}
	if _, ok := r.domains[d.Name]; ok {
		r.conflict("domain %q already registered", d.Name)
		return
	}
	effects := map[string]string{}
	namespaces := map[string]string{}
	targets := map[string]string{}
	aliases := map[string]string{}
	for _, o := range r.domains {
		for _, s := range o.Effects {
			effects[s.Kind] = o.Name
		}
		for _, ns := range o.FactNamespaces {
			namespaces[ns] = o.Name
		}
		for k := range o.TargetResolvers {
			targets[k] = o.Name
		}
		for k := range o.PreconditionAliases {
			aliases[k] = o.Name
		}
	}
	n := len(r.conflicts)
	claim := func(owners map[string]string, what, key string) {
		if key == "" {
			r.conflict("domain %q: %s with empty name", d.Name, what)
			return
		}
		if owner, ok := owners[key]; ok {
			r.conflict("domain %q: %s %q already registered by domain %q", d.Name, what, key, owner)
			return
		}
		owners[key] = d.Name
	}
	for _, s := range d.Effects {
		claim(effects, "effect kind", s.Kind)
	}
	for _, ns := range d.FactNamespaces {
		claim(namespaces, "fact namespace", ns)
	}
	for _, k := range slices.Sorted(maps.Keys(d.TargetResolvers)) {
		claim(targets, "target resolver", k)
	}
	for _, k := range slices.Sorted(maps.Keys(d.PreconditionAliases)) {
		claim(aliases, "precondition alias", k)
	}
	if len(r.conflicts) > n {
		return
	}
	r.domains[d.Name] = d
}

// sortedDomains returns the registered domains in name order.
func (r *Registry) sortedDomains() []Domain {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Domain, 0, len(r.domains))
	for _, name := range keysOf(r.domains) {
		out = append(out, r.domains[name])
	}
	return out
}

func (r *Registry) effectSpecs() map[string]EffectSpec {
	out := map[string]EffectSpec{}
	for _, d := range r.sortedDomains() {
		for _, s := range d.Effects {
			out[s.Kind] = s
		}
	}
	return out
}

func (r *Registry) preconditionAliases() map[string]string {
	out := map[string]string{}
	for _, d := range r.sortedDomains() {
		maps.Copy(out, d.PreconditionAliases)
	}
	return out
}

func (r *Registry) factNamespaces() []string {
	out := []string{}
	for _, d := range r.sortedDomains() {
		out = append(out, d.FactNamespaces...)
	}
	sort.Strings(out)
	return out
}

func (r *Registry) celOptions() []cel.EnvOption {
	var out []cel.EnvOption
	for _, d := range r.sortedDomains() {
		out = append(out, d.CELOptions...)
	}
	return out
}

func (r *Registry) validateHooks() []ValidateHook {
	var out []ValidateHook
	for _, d := range r.sortedDomains() {
		if d.Validate != nil {
			out = append(out, d.Validate)
		}
	}
	return out
}

func (r *Registry) domainRules() []RawRule {
	var out []RawRule
	for _, d := range r.sortedDomains() {
		out = append(out, d.Rules...)
	}
	return out
}

// bindDomains copies the registered domains' Decide-time contributions into cw.
func (r *Registry) bindDomains(cw *CompiledWorkflow) {
	cw.EffectSpecs = r.effectSpecs()
	cw.PreconditionAliases = r.preconditionAliases()
	cw.FactNamespaces = r.factNamespaces()
	cw.ProbeKinds = []string{EventStageChanged}
	probeSeen := map[string]bool{EventStageChanged: true, EventScheduleTick: true}
	wakeSeen := map[string]bool{}
	for _, d := range r.sortedDomains() {
		maps.Copy(cw.TargetResolvers, d.TargetResolvers)
		if d.CELVars != nil {
			cw.CELVarProviders = append(cw.CELVarProviders, d.CELVars)
		}
		if d.Reconcile != nil {
			cw.ReconcileHooks = append(cw.ReconcileHooks, d.Reconcile)
		}
		if d.RunKey != nil {
			cw.RunKeyFuncs = append(cw.RunKeyFuncs, d.RunKey)
		}
		if d.Filter != nil {
			cw.FilterMatchers = append(cw.FilterMatchers, d.Filter)
		}
		for _, k := range d.ProbeKinds {
			if k != "" && !probeSeen[k] {
				probeSeen[k] = true
				cw.ProbeKinds = append(cw.ProbeKinds, k)
			}
		}
		for _, k := range d.WaitWakeEvents {
			if k != "" && !wakeSeen[k] {
				wakeSeen[k] = true
				cw.WaitWakeEvents = append(cw.WaitWakeEvents, k)
			}
		}
	}
	cw.ProbeKinds = append(cw.ProbeKinds, EventScheduleTick)
}

// ListEffectKinds returns sorted names of engine-built-in plus all domain-registered effect kinds.
func (r *Registry) ListEffectKinds() []string {
	seen := map[string]bool{
		EffectStageSet:  true,
		EffectRunStart:  true,
		EffectRunCancel: true,
	}
	for k := range r.effectSpecs() {
		seen[k] = true
	}
	return keysOf(seen)
}

// NewJournal opens the journal plugin registered under name.
func (r *Registry) NewJournal(name string, cfg JournalConfig) (Journal, error) {
	r.mu.RLock()
	fn, ok := r.journals[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown journal %q (registered: %v)", name, r.ListJournals())
	}
	return fn(name, cfg)
}

// HasJournal reports whether a journal plugin is registered under name.
func (r *Registry) HasJournal(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.journals[name]
	return ok
}

func (r *Registry) NewTracker(name string, cfg ProviderConfig) (Tracker, error) {
	r.mu.RLock()
	fn, ok := r.trackers[cfg.Adapter]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown tracker adapter %q (registered: %v)", cfg.Adapter, r.ListTrackers())
	}
	return fn(name, cfg)
}

func (r *Registry) NewSurface(name string, cfg SurfaceConfig) (Surface, error) {
	r.mu.RLock()
	fn, ok := r.surfaces[cfg.Type]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown surface type %q (registered: %v)", cfg.Type, r.ListSurfaces())
	}
	return fn(name, cfg, r)
}

func (r *Registry) NewExecutor(name string, cfg ExecutorConfig) (Executor, error) {
	r.mu.RLock()
	fn, ok := r.execs[cfg.Type]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown executor type %q (registered: %v)", cfg.Type, r.ListExecutors())
	}
	return fn(name, cfg)
}

func (r *Registry) Agent(name string) (Agent, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.agents[name]
	return a, ok
}

func (r *Registry) NewEffectHandler(name string, cfg map[string]any) (EffectHandler, error) {
	r.mu.RLock()
	fn, ok := r.effects[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown effect handler %q (registered: %v)", name, r.ListEffectHandlers())
	}
	return fn(name, cfg)
}

func (r *Registry) HasTracker(adapter string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.trackers[adapter]
	return ok
}

func (r *Registry) HasSurface(kind string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.surfaces[kind]
	return ok
}

func (r *Registry) HasExecutor(kind string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.execs[kind]
	return ok
}

func (r *Registry) HasEffectHandler(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.effects[name]
	return ok
}

func (r *Registry) NewObserver(name, adapter string, cfg map[string]any) (Observer, error) {
	if adapter == "" {
		adapter = name
	}
	r.mu.RLock()
	fn, ok := r.observers[adapter]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown observer adapter %q (registered: %v)", adapter, r.ListObservers())
	}
	return fn(name, cfg)
}

func (r *Registry) HasObserver(adapter string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.observers[adapter]
	return ok
}

func (r *Registry) NewRunStats(name string, cfg RunStatsConfig) (RunStatsProvider, error) {
	r.mu.RLock()
	fn, ok := r.runStats[name]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("unknown run_stats provider %q (registered: %v)", name, r.ListRunStats())
	}
	return fn(name, cfg)
}

func (r *Registry) HasRunStats(adapter string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.runStats[adapter]
	return ok
}

func (r *Registry) ListTrackers() []string       { return sortedKeys(&r.mu, r.trackers) }
func (r *Registry) ListSurfaces() []string       { return sortedKeys(&r.mu, r.surfaces) }
func (r *Registry) ListExecutors() []string      { return sortedKeys(&r.mu, r.execs) }
func (r *Registry) ListAgents() []string         { return sortedKeys(&r.mu, r.agents) }
func (r *Registry) ListEffectHandlers() []string { return sortedKeys(&r.mu, r.effects) }
func (r *Registry) ListJournals() []string       { return sortedKeys(&r.mu, r.journals) }
func (r *Registry) ListObservers() []string      { return sortedKeys(&r.mu, r.observers) }
func (r *Registry) ListRunStats() []string       { return sortedKeys(&r.mu, r.runStats) }
func (r *Registry) ListPlugins() []string        { return sortedKeys(&r.mu, r.plugins) }

func sortedKeys[V any](mu *sync.RWMutex, m map[string]V) []string {
	mu.RLock()
	defer mu.RUnlock()
	return keysOf(m)
}

// keysOf returns the sorted keys of m, never nil: `factory plugins --json` prints nil as null.
func keysOf[V any](m map[string]V) []string {
	return append([]string{}, slices.Sorted(maps.Keys(m))...)
}
