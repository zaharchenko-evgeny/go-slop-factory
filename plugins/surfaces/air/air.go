// Package air is the surface that deploys the factory to JetBrains Air: one env-config per factory
// environment (air-backend /env-configs) and one automation per node and environment, carrying all
// the node's triggers, plus a scheduled reconcile automation (air-automations-backend). Run Now goes
// through air-automations-gateway. Only resources named "<factory>/..." are managed.
package air

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// Type is the surface type name in factory.yaml.
const Type = "air"

//go:embed doc.md
var doc string

//go:embed doc_run_stats.md
var runStatsDoc string

type plugin struct{}

// Plugin registers the "air" surface and the built-in trigger mappers.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "surface-air" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterSurface(Type, func(name string, cfg core.SurfaceConfig, reg *core.Registry) (core.Surface, error) {
		return New(name, cfg, reg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindSurface, Name: Type, ConfigPath: "factory.yaml: surfaces.<name>",
		Summary: "deploys env-configs and automations to JetBrains Air", Doc: doc,
		CapsFunc: docCaps,
	})
	r.RegisterRunStats(Type, func(name string, cfg core.RunStatsConfig) (core.RunStatsProvider, error) {
		return NewRunStats(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindRunStats, Name: Type, ConfigPath: "factory.yaml: surfaces.<name>.run_stats",
		Summary: "Queries task run counts and spend from the Air Cloud usage REST API", Doc: runStatsDoc,
	})
	core.ProvideSlot(r, core.ScheduleParserSlot, Type, core.ScheduleParser(parseIntervalSchedule))
	registerBuiltinMappers(r)
	return nil
}

// docCaps reports the effects and the trigger mappers whose adapter is a registered tracker or VCS.
func docCaps(r *core.Registry) map[string]any {
	adapters := append(r.ListTrackers(), vcs.ListAdapters(r)...)
	mappers := []string{}
	for _, m := range core.ListSlot(r, TriggerMapperSlot) {
		if slices.Contains(adapters, m) {
			mappers = append(mappers, m)
		}
	}
	return map[string]any{"effects": (&Surface{reg: r}).SupportedEffects(), "trigger_mappers": mappers}
}

// Config is the Air surface's surfaces.<name> block.
type Config struct {
	core.SurfaceConfig `yaml:"-"`
	ProjectID          string                    `yaml:"project_id,omitempty"`
	ReconcileCron      string                    `yaml:"reconcile_cron,omitempty"`
	HumanAutomations   bool                      `yaml:"human_automations,omitempty"`
	OutboundWebhooks   []any                     `yaml:"outbound_webhooks,omitempty"`
	Environments       map[string]map[string]any `yaml:"environments,omitempty"`
	Bots               map[string]map[string]any `yaml:"bots,omitempty"`
	Extra              map[string]any            `yaml:"extra,omitempty"`
}

// Surface implements core.Surface on JetBrains Air.
type Surface struct {
	name   string
	cfg    Config
	reg    *core.Registry
	client *http.Client
	getenv func(string) string
}

var (
	_ core.Surface        = (*Surface)(nil)
	_ core.JournalSurface = (*Surface)(nil)
)

// New builds an Air surface. extra.base_url (or AIR_API_URL) overrides https://api.jetbrains.cloud;
// extra.token_env and extra.<backend|automations|gateway>_token_env name the token variables.
func New(name string, cfg core.SurfaceConfig, reg *core.Registry) (*Surface, error) {
	if reg == nil {
		return nil, errors.New("air surface needs a registry")
	}
	c := Config{SurfaceConfig: cfg}
	if err := cfg.Decode(&c); err != nil {
		return nil, fmt.Errorf("surface %q: %w", name, err)
	}
	return &Surface{name: name, cfg: c, reg: reg, client: &http.Client{Timeout: 30 * time.Second}, getenv: os.Getenv}, nil
}

func (s *Surface) Name() string { return s.name }

// DefaultJournal reports that Air keeps no local journal.
func (s *Surface) DefaultJournal() string { return "none" }

func (s *Surface) extra(k string) string { v, _ := s.cfg.Extra[k].(string); return v }

// SupportedEffects lists every standard effect kind: in Air the engine runs inside the session,
// run.start is served by the automations and run.cancel stops the Air run.
func (s *Surface) SupportedEffects() []string {
	return s.reg.ListEffectKinds()
}

func (s *Surface) validate(def core.Definition) (*core.CompiledWorkflow, error) {
	cw, err := core.Compile(def, s.reg)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(core.ValidateAgainstRegistry(cw, s.reg, s.name)...); err != nil {
		return nil, err
	}
	return cw, nil
}

// current is what Air holds for this factory, by name.
type current struct{ envs, autos, bots map[string]object }

func (s *Surface) current(ctx context.Context, c *client, def core.Definition, withBots bool) (current, error) {
	prefix := def.Factory.Name + "/"
	cur := current{envs: map[string]object{}, autos: map[string]object{}, bots: map[string]object{}}
	keep := func(items []object, into map[string]object) {
		for _, it := range items {
			if n := str(it, "name"); strings.HasPrefix(n, prefix) {
				into[n] = it
			}
		}
	}
	envs, err := c.listEnvConfigs(ctx, s.cfg.ProjectID)
	if err != nil {
		return cur, err
	}
	keep(envs, cur.envs)
	autos, err := c.listAutomations(ctx, s.cfg.ProjectID)
	if err != nil {
		return cur, err
	}
	keep(autos, cur.autos)
	if withBots {
		bots, err := c.listBots(ctx, s.cfg.ProjectID)
		if err != nil {
			return cur, err
		}
		keep(bots, cur.bots)
	}
	return cur, nil
}

func ids(m map[string]object, id func(object) string) map[string]string {
	out := map[string]string{}
	for n, o := range m {
		out[n] = id(o)
	}
	return out
}

func stageNames(cw *core.CompiledWorkflow) []string { return sortedKeys(cw.Stages) }

// Plan diffs the desired env-configs, automations and bots against Air. Ids Air has not issued
// yet (a new env-config or upstream automation) show up as an update of their dependants.
func (s *Surface) Plan(ctx context.Context, def core.Definition) (core.Plan, error) {
	cw, err := s.validate(def)
	if err != nil {
		return core.Plan{}, err
	}
	want, err := s.desired(def)
	if err != nil {
		return core.Plan{}, err
	}
	c := s.newClient()
	cur, err := s.current(ctx, c, def, want.bots != nil)
	if err != nil {
		return core.Plan{}, err
	}
	envIDs := ids(cur.envs, func(o object) string { return str(o, "id") })
	autoIDs := ids(cur.autos, automationID)
	for n := range want.autos {
		if autoIDs[n] == "" {
			autoIDs[n] = "(pending)"
		}
	}
	autos := map[string]object{}
	for n, a := range want.autos {
		autos[n], _ = a.body(envIDs, autoIDs, "")
	}
	plan := core.Plan{Surface: s.name}
	plan.Items = append(plan.Items, diffItems("environment", want.envs, cur.envs)...)
	plan.Items = append(plan.Items, diffItems("automation", autos, cur.autos)...)
	if want.bots != nil {
		plan.Items = append(plan.Items, diffItems("bot", want.bots, cur.bots)...)
	}
	plan.Items = append(plan.Items, want.notes...)
	for _, t := range sortedKeys(def.Factory.Trackers) {
		plan.Items = append(plan.Items, core.PlanItem{Action: "update", Kind: "tracker-stages", Name: t, Detail: strings.Join(stageNames(cw), ",")})
	}
	return plan, nil
}

// defaultJournal is the journal plugin used when the surface config does not name one: Air keeps
// the state, so the surface itself stores nothing.
const defaultJournal = "none"

func (s *Surface) openJournal() (core.Journal, error) {
	kind := s.cfg.Journal
	if kind == "" {
		kind = defaultJournal
	}
	return s.reg.NewJournal(kind, core.JournalConfig{Extra: s.cfg.Extra})
}

// slackNotification is the snapshot notification from notifications.channels.slack, if any.
func slackNotification(def core.Definition) object {
	n := def.Factory.Notifications
	if n == nil {
		return nil
	}
	ch := n.Channels["slack"]
	if id := stringOf(ch["channel_id"]); id != "" {
		return object{"type": "SLACK", "config": object{"channelId": id}}
	}
	if id := stringOf(ch["user_id"]); id != "" {
		return object{"type": "SLACK", "config": object{"userId": id}}
	}
	return nil
}

// Apply converges Air to the definition (the plan is informational: Apply re-reads Air):
// env-configs first, then automations in upstream-first passes so each After chain resolves the real
// upstream automationId, then deletions, bots and the tracker stages. New automations stay paused.
func (s *Surface) Apply(ctx context.Context, def core.Definition, _ core.Plan) error {
	cw, err := s.validate(def)
	if err != nil {
		return err
	}
	j, err := s.openJournal()
	if err != nil {
		return err
	}
	if err := j.Close(); err != nil {
		return err
	}
	want, err := s.desired(def)
	if err != nil {
		return err
	}
	c := s.newClient()
	cur, err := s.current(ctx, c, def, want.bots != nil)
	if err != nil {
		return err
	}

	envIDs := map[string]string{}
	for _, n := range sortedKeys(want.envs) {
		w := want.envs[n]
		if h, ok := cur.envs[n]; ok {
			envIDs[n] = str(h, "id")
			if !subset(comparable(w), h) {
				if err := c.updateEnvConfig(ctx, envIDs[n], w); err != nil {
					return err
				}
			}
			continue
		}
		out, err := c.createEnvConfig(ctx, w)
		if err != nil {
			return err
		}
		if envIDs[n] = str(out, "id"); envIDs[n] == "" {
			return fmt.Errorf("air: env-config %q created without an id", n)
		}
	}

	autoIDs := ids(cur.autos, automationID)
	state := core.CloneMap(cur.autos) // last known Air copy, by name
	notify := slackNotification(def)
	// Pass 1 saves every automation whose upstreams are known; pass 2 (cycles only) adds the rest.
	for pass := 0; pass < 2; pass++ {
		for _, n := range want.order {
			body, count := want.autos[n].body(envIDs, autoIDs, autoIDs[n])
			if count == 0 {
				continue
			}
			if h, ok := state[n]; ok && subset(comparable(body), h) {
				continue
			}
			out, err := c.saveAutomation(ctx, body)
			if err != nil {
				return err
			}
			id := automationID(out)
			if id == "" {
				return fmt.Errorf("air: automation %q saved without an automationId", n)
			}
			if autoIDs[n] == "" && out["paused"] != true {
				if err := c.setPaused(ctx, id, true); err != nil { // deploy never starts work: Start does
					return err
				}
			}
			autoIDs[n], state[n] = id, comparable(body)
			if notify != nil {
				snap := snapshotID(out)
				if snap == "" {
					return fmt.Errorf("air: automation %q: no snapshot id to attach the Slack notification to", n)
				}
				if err := c.putNotification(ctx, snap, notify); err != nil {
					return err
				}
			}
		}
	}

	for _, n := range sortedKeys(cur.autos) {
		if _, ok := want.autos[n]; !ok {
			if err := c.deleteAutomation(ctx, automationID(cur.autos[n])); err != nil {
				return err
			}
		}
	}
	for _, n := range sortedKeys(cur.envs) {
		if _, ok := want.envs[n]; !ok {
			if err := c.deleteEnvConfig(ctx, str(cur.envs[n], "id")); err != nil {
				return err
			}
		}
	}
	if want.bots != nil {
		if err := s.applyBots(ctx, c, want.bots, cur.bots); err != nil {
			return err
		}
	}

	eng, err := core.NewEngine(cw, s.reg, core.EngineOptions{})
	if err != nil {
		return err
	}
	defer eng.Close()
	for _, n := range eng.TrackerNames() {
		tr, _ := eng.Tracker(n)
		if err := tr.EnsureStages(ctx, stageNames(cw)); err != nil {
			return fmt.Errorf("ensure stages on tracker %q: %w", n, err)
		}
	}
	return nil
}

func (s *Surface) applyBots(ctx context.Context, c *client, want, have map[string]object) error {
	for _, it := range diffItems("bot", want, have) {
		var err error
		switch it.Action {
		case "create":
			err = c.createBot(ctx, want[it.Name])
		case "update":
			err = c.updateBot(ctx, botID(have[it.Name]), want[it.Name])
		case "delete":
			err = c.deleteBot(ctx, botID(have[it.Name]))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Surface) botsConfigured() bool {
	return len(s.cfg.Bots) > 0
}

func (s *Surface) setPaused(ctx context.Context, def core.Definition, paused bool) error {
	c := s.newClient()
	cur, err := s.current(ctx, c, def, false)
	if err != nil {
		return err
	}
	if len(cur.autos) == 0 && !paused {
		return fmt.Errorf("factory %q has no automations in Air: run deploy first", def.Factory.Name)
	}
	for _, n := range sortedKeys(cur.autos) {
		a := cur.autos[n]
		if a["paused"] == paused {
			continue
		}
		if err := c.setPaused(ctx, automationID(a), paused); err != nil {
			return err
		}
	}
	return nil
}

// Start resumes every automation of the factory.
func (s *Surface) Start(ctx context.Context, def core.Definition, _ core.StartOpts) error {
	return s.setPaused(ctx, def, false)
}

// Stop pauses every automation of the factory. Air has no process to kill, so now makes no difference.
func (s *Surface) Stop(ctx context.Context, def core.Definition, _ bool) error {
	return s.setPaused(ctx, def, true)
}

// Remove deletes the factory's automations, then its env-configs and bots. Air keeps no state of
// ours, so purge changes nothing.
func (s *Surface) Remove(ctx context.Context, def core.Definition, _ bool) error {
	c := s.newClient()
	cur, err := s.current(ctx, c, def, s.botsConfigured())
	if err != nil {
		return err
	}
	for _, n := range sortedKeys(cur.autos) {
		if err := c.deleteAutomation(ctx, automationID(cur.autos[n])); err != nil {
			return err
		}
	}
	for _, n := range sortedKeys(cur.envs) {
		if err := c.deleteEnvConfig(ctx, str(cur.envs[n], "id")); err != nil {
			return err
		}
	}
	for _, n := range sortedKeys(cur.bots) {
		if err := c.deleteBot(ctx, botID(cur.bots[n])); err != nil {
			return err
		}
	}
	return nil
}

// Status summarizes what is deployed and running (not paused).
func (s *Surface) Status(ctx context.Context, def core.Definition) (core.SurfaceStatus, error) {
	st := core.SurfaceStatus{Surface: s.name}
	cur, err := s.current(ctx, s.newClient(), def, false)
	if err != nil {
		return st, err
	}
	running := 0
	for _, a := range cur.autos {
		if a["paused"] == false {
			running++
		}
	}
	st.Deployed = len(cur.autos)+len(cur.envs) > 0
	st.Running = running > 0
	st.Detail = fmt.Sprintf("%d/%d automations running, %d environments", running, len(cur.autos), len(cur.envs))
	return st, nil
}

func (s *Surface) openTickEngine(ctx context.Context, def core.Definition) (*core.Engine, func(), error) {
	cw, err := s.validate(def)
	if err != nil {
		return nil, nil, err
	}
	obs, err := core.OpenObserver(ctx, def, s.reg)
	if err != nil {
		return nil, nil, err
	}
	stats, closer, err := s.OpenRunStats(ctx, cw, nil)
	closeResources := func() {
		if closer != nil {
			_ = closer.Close()
		}
		_ = core.CloseObserver(ctx, obs)
	}
	if err != nil {
		closeResources()
		return nil, nil, err
	}
	eng, err := core.NewEngine(cw, s.reg, core.EngineOptions{Observer: obs, RunStats: stats})
	if err != nil {
		closeResources()
		return nil, nil, err
	}
	return eng, func() {
		_ = eng.Close()
		closeResources()
	}, nil
}

// RunTask executes one tick for a task. In an Air session (AIR_SESSION=1 or AIR_EVENT_KIND set), or
// with DryRun/Step, run.start is acknowledged only, because the session itself is the agent run.
// With AIR_GATEWAY_INVOKE=1 or extra.gateway_invoke outside a session, run.start fires the node's
// automation through the gateway (Run Now). run.cancel always stops the Air run.
// DryRun decides without applying; Step is Air's gate mode (decide only).
func (s *Surface) RunTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts core.RunOpts) (*core.TickResult, error) {
	eng, closeEngine, err := s.openTickEngine(ctx, def)
	if err != nil {
		return nil, err
	}
	defer closeEngine()
	cw := eng.Workflow()
	envName, _, tracker, err := eng.ResolveEnvironment(ctx, opts.Environment, ref.Tracker, ref.ID)
	if err != nil {
		return nil, err
	}
	dry := opts.DryRun || opts.Step
	runs := s.runs(def, envName, dry)
	ref.Tracker = tracker
	facts, err := eng.ReadFacts(ctx, envName, ref, nil)
	if err != nil {
		return nil, err
	}
	ref = core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
	var kinds []string // none: the default probe order
	if k := s.getenv("AIR_EVENT_KIND"); k != "" {
		kinds = []string{k}
	}
	var res *core.TickResult
	nonce := fmt.Sprint(time.Now().UnixNano())
	for _, ev := range core.ProbeEvents(cw, envName, ref, facts.Task.Stage, nonce, kinds...) {
		pr, perr := eng.ProcessEvent(ctx, ev, nil, core.ProcessOpts{DryRun: dry, Runs: runs})
		if pr != nil {
			res = pr.Tick
		}
		if perr != nil {
			return res, perr
		}
		if res != nil && len(res.Effects) > 0 {
			break
		}
	}
	return res, nil
}

// Submit applies d at once through a local engine. Air keeps no journal, so d is not durable and
// nothing is queued.
func (s *Surface) Submit(ctx context.Context, def core.Definition, d core.Delivery) (core.SubmitResult, error) {
	eng, closeEngine, err := s.openTickEngine(ctx, def)
	if err != nil {
		return core.SubmitResult{}, err
	}
	defer closeEngine()
	ev := d.Event
	envName, _, tracker, err := eng.ResolveEnvironment(ctx, ev.Environment, ev.Task.Tracker, ev.Task.ID)
	if err != nil {
		return core.SubmitResult{}, err
	}
	ev.Environment = envName
	if ev.Task.ID != "" {
		ev.Task.Tracker = tracker
	}
	pr, err := eng.ProcessEvent(ctx, ev, d.Run, core.ProcessOpts{Runs: s.runs(def, envName, false)})
	if pr == nil {
		return core.SubmitResult{}, err
	}
	return core.SubmitResult{Tick: pr.Tick}, err
}

// runs is the run control of one tick. In an Air session (AIR_SESSION=1 or AIR_EVENT_KIND set), or
// when dry, run.start is acknowledged only, because the session itself is the agent run. With
// AIR_GATEWAY_INVOKE=1 or extra.gateway_invoke outside a session, run.start fires the node's
// automation through the gateway.
func (s *Surface) runs(def core.Definition, envName string, dry bool) airRuns {
	inSession := s.getenv("AIR_SESSION") == "1" || s.getenv("AIR_EVENT_KIND") != "" || dry
	gateway := s.getenv("AIR_GATEWAY_INVOKE") == "1" || s.cfg.Extra["gateway_invoke"] == true
	runs := airRuns{s: s}
	if !inSession && gateway {
		runs.def, runs.envName = &def, envName
	}
	return runs
}

// airRuns acknowledges run.start, or with def set starts it through the gateway (Run Now), and
// stops the Air run for run.cancel.
type airRuns struct {
	s       *Surface
	def     *core.Definition
	envName string
}

func (r airRuns) StartRun(ctx context.Context, eff core.Effect, facts core.Facts) error {
	if r.def == nil {
		return nil
	}
	return r.s.runNow(ctx, *r.def, r.envName, eff, facts)
}

func (r airRuns) CancelRun(ctx context.Context, eff core.Effect, facts core.Facts) error {
	runID := stringOf(eff.Args["run_id"])
	if runID == "" && facts.Run != nil {
		runID = facts.Run.ActiveRunID
	}
	if runID == "" {
		return nil // nothing is running
	}
	return r.s.newClient().stopRun(ctx, runID)
}

// runNow starts the node's automation through the gateway for a run.start effect.
func (s *Surface) runNow(ctx context.Context, def core.Definition, envName string, eff core.Effect, facts core.Facts) error {
	node := stringOf(eff.Args["node"])
	name := fmt.Sprintf("%s/%s@%s", def.Factory.Name, node, envName)
	c := s.newClient()
	autos, err := c.listAutomations(ctx, s.cfg.ProjectID)
	if err != nil {
		return err
	}
	for _, a := range autos {
		if str(a, "name") != name {
			continue
		}
		primary, _, err := splitRepos(envName, def.Factory.Environments[envName])
		if err != nil {
			return err
		}
		_, err = c.runNow(ctx, automationID(a), object{
			"outputBehaviour": firstNonEmpty(stringOf(eff.Args["output"]), string(core.OutputReadOnly)),
			"sourceBranch":    firstNonEmpty(primary.Branch, "main"),
			"taskId":          facts.Task.ID, "tracker": facts.Task.Tracker,
		})
		return err
	}
	return fmt.Errorf("air: no automation %q to run: deploy first", name)
}
