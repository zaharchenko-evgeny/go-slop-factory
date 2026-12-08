// Package air is the surface that deploys the factory to Air Cloud: one Air environment per
// factory environment (repos, domains, pinned factory binary + tool setup script, MCP connectors)
// and automations that fire the factory (one per node trigger plus one scheduled reconcile).
//
// The Air REST contract this client speaks (all JSON, bearer token from AIR_API_TOKEN):
//
//	GET    /projects/{project}/{kind}        -> {"items":[{"id","name","enabled","spec":{...}}]}
//	POST   /projects/{project}/{kind}        {"name","spec","enabled"} -> resource
//	PUT    /projects/{project}/{kind}/{id}   {"name","spec"}            -> resource
//	PATCH  /projects/{project}/automations/{id} {"enabled": bool}
//	DELETE /projects/{project}/{kind}/{id}
//
// with kind = environments | automations. Only resources named "<factory>/..." are managed.
package air

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Type is the surface type name in factory.yaml.
const Type = "air"

const (
	defaultBaseURL  = "https://air.jetbrains.com/api/v1" // shortcut: unverified default, override with extra.base_url or AIR_API_URL
	defaultTokenEnv = "AIR_API_TOKEN"
	defaultCron     = "*/15 * * * *"
	kindEnv         = "environments"
	kindAutomation  = "automations"
)

type plugin struct{}

// Plugin registers the "air" surface.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "surface-air" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterSurface(Type, func(name string, cfg core.SurfaceConfig, reg *core.Registry) (core.Surface, error) {
		return New(name, cfg, reg)
	})
	r.RegisterRunStats(Type, func(name string, cfg core.RunStatsConfig) (core.RunStatsProvider, error) {
		return NewRunStats(name, cfg)
	})
	return nil
}

// Surface implements core.Surface on Air Cloud.
type Surface struct {
	name   string
	cfg    core.SurfaceConfig
	reg    *core.Registry
	client *http.Client
	getenv func(string) string
}

var _ core.Surface = (*Surface)(nil)

// New builds an Air surface. extra.base_url overrides the API URL (tests point it at httptest),
// extra.token_env the name of the variable that holds the API token.
func New(name string, cfg core.SurfaceConfig, reg *core.Registry) (*Surface, error) {
	if reg == nil {
		return nil, errors.New("air surface needs a registry")
	}
	return &Surface{name: name, cfg: cfg, reg: reg, client: &http.Client{Timeout: 30 * time.Second}, getenv: os.Getenv}, nil
}

func (s *Surface) Name() string { return s.name }

// SupportedEffects lists every standard effect kind: in Air the engine runs inside the session
// and run.start is served by the automations.
func (s *Surface) SupportedEffects() []string {
	return []string{
		core.EffectStageSet, core.EffectLabelSet, core.EffectLabelUnset, core.EffectFieldSet,
		core.EffectCommentPut, core.EffectCommentUpsert, core.EffectAssign, core.EffectIssueCreate,
		core.EffectLessonRecord, core.EffectBlockerPark, core.EffectPROpen, core.EffectReviewPut,
		core.EffectPRRequestReviewers, core.EffectPRMirrorStage, core.EffectBranchUpdate, core.EffectMerge,
		core.EffectRunStart, core.EffectRunCancel, core.EffectNotify, core.EffectLogPut,
	}
}

// ---- REST client ----

type resource struct {
	ID      string         `json:"id,omitempty"`
	Name    string         `json:"name"`
	Enabled bool           `json:"enabled"`
	Spec    map[string]any `json:"spec"`
}

type remote struct {
	base, project, token string
	hc                   *http.Client
}

func (s *Surface) remote() (*remote, error) {
	extra := func(k string) string { v, _ := s.cfg.Extra[k].(string); return v }
	if s.cfg.ProjectID == "" {
		return nil, fmt.Errorf("surface %q: project_id is required", s.name)
	}
	tokenEnv := firstNonEmpty(extra("token_env"), defaultTokenEnv)
	token := s.getenv(tokenEnv)
	if token == "" {
		return nil, fmt.Errorf("surface %q: %s is not set", s.name, tokenEnv)
	}
	base := firstNonEmpty(extra("base_url"), s.getenv("AIR_API_URL"), defaultBaseURL)
	return &remote{base: strings.TrimRight(base, "/"), project: s.cfg.ProjectID, token: token, hc: s.client}, nil
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

func (r *remote) do(ctx context.Context, method, kind, id string, in, out any) error {
	u := r.base + "/projects/" + url.PathEscape(r.project) + "/" + kind
	if id != "" {
		u += "/" + url.PathEscape(id)
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.hc.Do(req)
	if err != nil {
		return fmt.Errorf("air %s %s: %w", method, u, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("air %s %s: %s: %s", method, u, resp.Status, strings.TrimSpace(string(data)))
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("air %s %s: decode response: %w", method, u, err)
		}
	}
	return nil
}

func (r *remote) list(ctx context.Context, kind string) ([]resource, error) {
	var out struct {
		Items []resource `json:"items"`
	}
	if err := r.do(ctx, http.MethodGet, kind, "", nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// ---- desired state ----

type desired struct {
	envs  map[string]resource // by remote name
	autos map[string]resource
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// nodeEnvs returns the environments a node applies to, sorted.
func nodeEnvs(def core.Definition, node core.NodeSpec) []string {
	envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
	sort.Strings(envs)
	return envs
}

func isHuman(def core.Definition, node core.NodeSpec) bool {
	a, ok := def.Factory.Agents[node.Agent]
	return ok && a.Harness == "human"
}

func dedupe(lists ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		for _, s := range l {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// envRoles lists the roles of the agents whose nodes run in envName, plus its standalone roles.
func envRoles(def core.Definition, envName string) []string {
	roles := append([]string(nil), def.Factory.Environments[envName].Roles...)
	for _, n := range sortedKeys(def.Workflow.Nodes) {
		node := def.Workflow.Nodes[n]
		for _, e := range nodeEnvs(def, node) {
			if e == envName {
				roles = append(roles, def.Factory.Agents[node.Agent].Role)
			}
		}
	}
	var out []string
	for _, r := range dedupe(roles) {
		if _, ok := def.Factory.Roles[r]; ok {
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}

// setupScript installs the pinned factory binary and the environment's tools (defaults, environment and role tools).
func setupScript(def core.Definition, envName string) (string, error) {
	env := def.Factory.Environments[envName]
	var b strings.Builder
	b.WriteString("set -euo pipefail\n")
	if bin, ok := def.Factory.Targets[Type]["binary"].(map[string]any); ok {
		u, _ := bin["url"].(string)
		sum, _ := bin["sha256"].(string)
		if u == "" || sum == "" {
			return "", errors.New("targets.air.binary needs url and sha256")
		}
		fmt.Fprintf(&b, "curl -fsSL %s -o /usr/local/bin/factory\necho %s | sha256sum -c -\nchmod +x /usr/local/bin/factory\n",
			quote(u), quote(sum+"  /usr/local/bin/factory"))
	}
	tools := dedupe(def.Factory.Defaults.Tools, env.Tools)
	for _, r := range envRoles(def, envName) {
		tools = dedupe(tools, def.Factory.Roles[r].Tools)
	}
	for _, name := range tools {
		spec, ok := def.Factory.Tools[name]
		if !ok {
			return "", fmt.Errorf("environment %q: unknown tool %q", envName, name)
		}
		for _, p := range spec.UV {
			fmt.Fprintf(&b, "uv tool install %s\n", quote(p))
		}
		for _, p := range spec.NPM {
			fmt.Fprintf(&b, "npm install -g %s\n", quote(p))
		}
		for _, t := range spec.Bin {
			sum := firstNonEmpty(t.SHA256["linux/amd64"], t.SHA256["linux/arm64"])
			dst := "/usr/local/bin/" + t.Name
			fmt.Fprintf(&b, "curl -fsSL %s -o /tmp/%s.dl\necho %s | sha256sum -c -\n", quote(t.URL), t.Name, quote(sum+"  /tmp/"+t.Name+".dl"))
			if t.Member != "" {
				fmt.Fprintf(&b, "tar -xzOf /tmp/%s.dl %s > %s\n", t.Name, quote(t.Member), dst)
			} else {
				fmt.Fprintf(&b, "cp /tmp/%s.dl %s\n", t.Name, dst)
			}
			fmt.Fprintf(&b, "chmod +x %s\nrm /tmp/%s.dl\n", dst, t.Name)
		}
		if spec.Script != "" {
			p := spec.Script
			if !strings.HasPrefix(p, "/") {
				p = def.Dir + "/" + p
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return "", fmt.Errorf("tool %q script: %w", name, err)
			}
			b.Write(bytes.TrimRight(data, "\n"))
			b.WriteByte('\n')
		}
	}
	if env.Setup != "" {
		b.WriteString(strings.TrimRight(env.Setup, "\n") + "\n")
	}
	return b.String(), nil
}

// NodeArgv is the factory command line an Air automation runs for one node in one environment.
// It is a real `factory` invocation: global flags first, then the tick command.
func NodeArgv(surface, envName, nodeName string) []string {
	return []string{"factory", "--surface", surface, "tick", "--env", envName, "--node", nodeName}
}

// ReconcileArgv is the factory command line of the scheduled reconcile automation.
func ReconcileArgv(surface string) []string {
	return []string{"factory", "--surface", surface, "tick", "--all"}
}

func (s *Surface) desired(def core.Definition) (desired, error) {
	fc := def.Factory
	prefix := fc.Name + "/"
	d := desired{envs: map[string]resource{}, autos: map[string]resource{}}
	for _, envName := range sortedKeys(fc.Environments) {
		env := fc.Environments[envName]
		repos := make([]map[string]any, 0, len(env.Repos))
		for _, r := range env.Repos {
			repos = append(repos, map[string]any{"name": r.Name, "url": r.URL, "branch": r.Branch, "write": r.Write})
		}
		script, err := setupScript(def, envName)
		if err != nil {
			return d, err
		}
		var connectors []map[string]any
		mcps := def.Factory.Defaults.MCPs
		for _, r := range envRoles(def, envName) {
			mcps = dedupe(mcps, fc.Roles[r].MCPs)
		}
		sort.Strings(mcps)
		for _, m := range dedupe(mcps) {
			if spec, ok := fc.MCPs[m]; ok && spec.Air != nil {
				connectors = append(connectors, map[string]any{"name": m, "connector": spec.Air.Connector, "read_only": spec.ReadOnly})
			}
		}
		allow := append([]string(nil), env.Network.Allow...)
		sort.Strings(allow)
		d.envs[prefix+envName] = resource{Name: prefix + envName, Spec: map[string]any{
			"repos": repos, "domains": allow, "network_mode": env.Network.Mode,
			"setup_script": script, "mcp_connectors": connectors, "tracker": env.Tracker, "vm": env.VM,
		}}
	}
	cron := defaultCron
	if v, ok := fc.Targets[Type]["reconcile_cron"].(string); ok && v != "" {
		cron = v
	}
	for _, nodeName := range sortedKeys(def.Workflow.Nodes) {
		node := def.Workflow.Nodes[nodeName]
		if isHuman(def, node) {
			continue
		}
		agent := fc.Agents[node.Agent]
		type trig struct {
			label string
			spec  map[string]any
		}
		var trigs []trig
		for _, ev := range node.On {
			trigs = append(trigs, trig{ev, map[string]any{"type": "event", "event": ev, "filter": node.When}})
		}
		if node.Schedule != "" {
			trigs = append(trigs, trig{"schedule", map[string]any{"type": "schedule", "cron": node.Schedule, "filter": node.When}})
		}
		for _, envName := range nodeEnvs(def, node) {
			for _, t := range trigs {
				name := fmt.Sprintf("%s%s/%s@%s", prefix, nodeName, t.label, envName)
				d.autos[name] = resource{Name: name, Spec: map[string]any{
					"environment": prefix + envName, "trigger": t.spec, "node": nodeName, "output": node.Output,
					"agent": map[string]any{"name": node.Agent, "role": agent.Role, "harness": firstNonEmpty(agent.Harness, fc.Defaults.Harness),
						"model": fc.ResolveModel(agent.Model), "reasoning": agent.Reasoning},
					"command": NodeArgv(s.name, envName, nodeName),
				}}
			}
		}
	}
	if envs := sortedKeys(fc.Environments); len(envs) > 0 {
		name := prefix + "reconcile"
		d.autos[name] = resource{Name: name, Spec: map[string]any{
			"environment": prefix + envs[0], "trigger": map[string]any{"type": "schedule", "cron": cron},
			"command": ReconcileArgv(s.name),
		}}
	}
	// Round-trip through JSON so specs compare equal to what the server returns.
	for _, m := range []map[string]resource{d.envs, d.autos} {
		for k, r := range m {
			b, err := json.Marshal(r.Spec)
			if err != nil {
				return d, err
			}
			var spec map[string]any
			if err := json.Unmarshal(b, &spec); err != nil {
				return d, err
			}
			r.Spec = spec
			m[k] = r
		}
	}
	return d, nil
}

// ---- plan / apply ----

func (s *Surface) validate(def core.Definition) (*core.CompiledWorkflow, error) {
	cw, err := core.Compile(def)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(core.ValidateAgainstRegistry(cw, s.reg, s.name)...); err != nil {
		return nil, err
	}
	return cw, nil
}

type current struct{ envs, autos map[string]resource }

func (r *remote) current(ctx context.Context, prefix string) (current, error) {
	c := current{envs: map[string]resource{}, autos: map[string]resource{}}
	for kind, m := range map[string]map[string]resource{kindEnv: c.envs, kindAutomation: c.autos} {
		items, err := r.list(ctx, kind)
		if err != nil {
			return c, err
		}
		for _, it := range items {
			if strings.HasPrefix(it.Name, prefix) {
				m[it.Name] = it
			}
		}
	}
	return c, nil
}

func diff(kind string, want, have map[string]resource) []core.PlanItem {
	var items []core.PlanItem
	names := map[string]bool{}
	for n := range want {
		names[n] = true
	}
	for n := range have {
		names[n] = true
	}
	for _, n := range sortedKeys(names) {
		w, wok := want[n]
		h, hok := have[n]
		switch {
		case wok && !hok:
			items = append(items, core.PlanItem{Action: "create", Kind: kind, Name: n})
		case !wok && hok:
			items = append(items, core.PlanItem{Action: "delete", Kind: kind, Name: n})
		case !reflect.DeepEqual(w.Spec, h.Spec):
			items = append(items, core.PlanItem{Action: "update", Kind: kind, Name: n, Detail: changedKeys(w.Spec, h.Spec)})
		default:
			items = append(items, core.PlanItem{Action: "noop", Kind: kind, Name: n})
		}
	}
	return items
}

func changedKeys(a, b map[string]any) string {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var out []string
	for _, k := range sortedKeys(keys) {
		if !reflect.DeepEqual(a[k], b[k]) {
			out = append(out, k)
		}
	}
	return "changed: " + strings.Join(out, ", ")
}

func stageNames(cw *core.CompiledWorkflow) []string { return sortedKeys(cw.Stages) }

// Plan diffs the desired environments and automations against Air.
func (s *Surface) Plan(ctx context.Context, def core.Definition) (core.Plan, error) {
	cw, err := s.validate(def)
	if err != nil {
		return core.Plan{}, err
	}
	want, err := s.desired(def)
	if err != nil {
		return core.Plan{}, err
	}
	rem, err := s.remote()
	if err != nil {
		return core.Plan{}, err
	}
	have, err := rem.current(ctx, def.Factory.Name+"/")
	if err != nil {
		return core.Plan{}, err
	}
	plan := core.Plan{Surface: s.name}
	plan.Items = append(plan.Items, diff("environment", want.envs, have.envs)...)
	plan.Items = append(plan.Items, diff("automation", want.autos, have.autos)...)
	for _, t := range sortedKeys(def.Factory.Trackers) {
		plan.Items = append(plan.Items, core.PlanItem{Action: "update", Kind: "tracker-stages", Name: t, Detail: strings.Join(stageNames(cw), ",")})
	}
	return plan, nil
}

// defaultJournal is the journal plugin used when the surface config does not name one: Air keeps
// the state, so the surface itself stores nothing.
const defaultJournal = "none"

// openJournal opens the journal plugin the surface is configured with.
func (s *Surface) openJournal() (core.Journal, error) {
	kind := s.cfg.Journal
	if kind == "" {
		kind = defaultJournal
	}
	return s.reg.NewJournal(kind, core.JournalConfig{Extra: s.cfg.Extra})
}

// Apply creates and updates environments, then automations (paused on create), deletes what is no
// longer declared, and ensures the tracker stages. An empty plan is recomputed.
func (s *Surface) Apply(ctx context.Context, def core.Definition, plan core.Plan) error {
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
	if len(plan.Items) == 0 {
		if plan, err = s.Plan(ctx, def); err != nil {
			return err
		}
	}
	want, err := s.desired(def)
	if err != nil {
		return err
	}
	rem, err := s.remote()
	if err != nil {
		return err
	}
	have, err := rem.current(ctx, def.Factory.Name+"/")
	if err != nil {
		return err
	}
	upsert := func(kind string, items []core.PlanItem, w, h map[string]resource) error {
		for _, it := range items {
			if it.Action != "create" && it.Action != "update" {
				continue
			}
			res, ok := w[it.Name]
			if !ok {
				return fmt.Errorf("plan item %s %q is not declared in the definition", it.Kind, it.Name)
			}
			if cur, exists := h[it.Name]; exists {
				if err := rem.do(ctx, http.MethodPut, kind, cur.ID, map[string]any{"name": res.Name, "spec": res.Spec}, nil); err != nil {
					return err
				}
			} else if err := rem.do(ctx, http.MethodPost, kind, "", map[string]any{"name": res.Name, "spec": res.Spec, "enabled": false}, nil); err != nil {
				return err
			}
		}
		return nil
	}
	byKind := func(kind string) []core.PlanItem {
		var out []core.PlanItem
		for _, it := range plan.Items {
			if it.Kind == kind {
				out = append(out, it)
			}
		}
		return out
	}
	if err := upsert(kindEnv, byKind("environment"), want.envs, have.envs); err != nil {
		return err
	}
	if err := upsert(kindAutomation, byKind("automation"), want.autos, have.autos); err != nil {
		return err
	}
	for _, p := range []struct {
		kind, planKind string
		have           map[string]resource
	}{{kindAutomation, "automation", have.autos}, {kindEnv, "environment", have.envs}} {
		for _, it := range byKind(p.planKind) {
			if it.Action != "delete" {
				continue
			}
			if cur, ok := p.have[it.Name]; ok {
				if err := rem.do(ctx, http.MethodDelete, p.kind, cur.ID, nil, nil); err != nil {
					return err
				}
			}
		}
	}
	eng, err := core.NewEngine(cw, s.reg)
	if err != nil {
		return err
	}
	for _, n := range sortedKeys(eng.Trackers) {
		if err := eng.Trackers[n].EnsureStages(ctx, stageNames(cw)); err != nil {
			return fmt.Errorf("ensure stages on tracker %q: %w", n, err)
		}
	}
	return nil
}

func (s *Surface) managed(ctx context.Context, def core.Definition) (*remote, current, error) {
	rem, err := s.remote()
	if err != nil {
		return nil, current{}, err
	}
	cur, err := rem.current(ctx, def.Factory.Name+"/")
	return rem, cur, err
}

func (s *Surface) setEnabled(ctx context.Context, def core.Definition, on bool) error {
	rem, cur, err := s.managed(ctx, def)
	if err != nil {
		return err
	}
	if len(cur.autos) == 0 && on {
		return fmt.Errorf("factory %q has no automations in Air: run deploy first", def.Factory.Name)
	}
	for _, n := range sortedKeys(cur.autos) {
		a := cur.autos[n]
		if a.Enabled == on {
			continue
		}
		if err := rem.do(ctx, http.MethodPatch, kindAutomation, a.ID, map[string]any{"enabled": on}, nil); err != nil {
			return err
		}
	}
	return nil
}

// Start enables every automation of the factory.
func (s *Surface) Start(ctx context.Context, def core.Definition, opts core.StartOpts) error {
	return s.setEnabled(ctx, def, true)
}

// Stop pauses every automation of the factory. Air has no process to kill, so now makes no difference.
func (s *Surface) Stop(ctx context.Context, def core.Definition, now bool) error {
	return s.setEnabled(ctx, def, false)
}

// Remove deletes the factory's automations, then its environments. Air keeps no state of ours, so purge changes nothing.
func (s *Surface) Remove(ctx context.Context, def core.Definition, purge bool) error {
	rem, cur, err := s.managed(ctx, def)
	if err != nil {
		return err
	}
	for _, p := range []struct {
		kind string
		m    map[string]resource
	}{{kindAutomation, cur.autos}, {kindEnv, cur.envs}} {
		for _, n := range sortedKeys(p.m) {
			if err := rem.do(ctx, http.MethodDelete, p.kind, p.m[n].ID, nil, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// Status summarizes what is deployed and enabled.
func (s *Surface) Status(ctx context.Context, def core.Definition) (core.SurfaceStatus, error) {
	st := core.SurfaceStatus{Surface: s.name}
	_, cur, err := s.managed(ctx, def)
	if err != nil {
		return st, err
	}
	enabled := 0
	for _, a := range cur.autos {
		if a.Enabled {
			enabled++
		}
	}
	st.Deployed = len(cur.autos)+len(cur.envs) > 0
	st.Running = enabled > 0
	st.Detail = fmt.Sprintf("%d/%d automations enabled, %d environments", enabled, len(cur.autos), len(cur.envs))
	return st, nil
}

// RunTask executes one in-session tick for a task: the Air automation (or its agent session) calls
// it with the event in AIR_EVENT_KIND (default: try stage.changed, then schedule.tick).
// DryRun decides without applying. Step is Air's gate mode: decide only, so the session can ask
// "should the agent run?" before doing any work. run.start is acknowledged but not launched, because
// the Air session itself is the agent run.
func (s *Surface) RunTask(ctx context.Context, def core.Definition, ref core.TaskRef, opts core.RunOpts) (*core.TickResult, error) {
	cw, err := s.validate(def)
	if err != nil {
		return nil, err
	}
	eng, err := core.NewEngine(cw, s.reg)
	if err != nil {
		return nil, err
	}
	obs, err := core.OpenObserver(def, s.reg)
	if err != nil {
		return nil, err
	}
	defer obs.Close(context.Background())
	eng.Observer = obs
	eng.RunStarter = func(context.Context, core.Effect, core.Facts) error { return nil }
	envName, _, tracker, err := eng.ResolveEnvironment(ctx, opts.Environment, ref.Tracker, ref.ID)
	if err != nil {
		return nil, err
	}
	ref.Tracker = tracker
	facts, err := eng.ReadFacts(ctx, envName, ref, nil)
	if err != nil {
		return nil, err
	}
	ref = core.TaskRef{Tracker: facts.Task.Tracker, ID: facts.Task.ID}
	dry := opts.DryRun || opts.Step
	var kinds []string // none: the default probe order
	if k := s.getenv("AIR_EVENT_KIND"); k != "" {
		kinds = []string{k}
	}
	var res *core.TickResult
	nonce := fmt.Sprint(time.Now().UnixNano())
	for _, ev := range core.ProbeEvents(envName, ref, facts.Task.Stage, nonce, kinds...) {
		if res, err = eng.Tick(ctx, ev, nil, dry); err != nil {
			return res, err
		}
		if len(res.Effects) > 0 {
			break
		}
	}
	return res, nil
}
