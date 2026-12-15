package air

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"cmp"
	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	vcskit "github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
	"maps"
	"slices"
)

// ---- Air wire types (CreateAutomationRequest and its parts) ----

type repository struct {
	FullName  string `json:"fullName"`
	CloneURL  string `json:"cloneUrl"`
	BrowseURL string `json:"browseUrl"`
	Provider  string `json:"provider"`
	// Compared against Air's serviceHost; never sent, because Air 400s an automation repository with host.
	Host string `json:"-"`
}

type agentAndModel struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	IsDefault       bool   `json:"isDefault"`
	AgentID         string `json:"agentId,omitempty"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

type triggerVcs struct {
	SourceBranch        string `json:"sourceBranch,omitempty"`
	OutputBehaviour     string `json:"outputBehaviour,omitempty"`
	ResultsBranchPrefix string `json:"resultsBranchPrefix,omitempty"`
}

type additionalRepo struct {
	Repository repository `json:"repository"`
	Branch     string     `json:"branch"`
}

type webhook struct {
	URL string `json:"url"`
}

type automation struct {
	ID                     *string          `json:"id"` // null creates; a real id writes a new snapshot
	Name                   string           `json:"name"`
	ProjectID              string           `json:"projectId,omitempty"`
	Prompt                 string           `json:"prompt"`
	Repository             repository       `json:"repository"`
	AdditionalRepositories []additionalRepo `json:"additionalRepositories,omitempty"`
	Branch                 string           `json:"branch"`
	Executor               string           `json:"executor"`
	AgentAndModel          *agentAndModel   `json:"agentAndModel,omitempty"`
	OutputDescription      string           `json:"outputDescription,omitempty"`
	Triggers               []Trigger        `json:"triggers"`
	TriggerVcs             []triggerVcs     `json:"triggerVcs"`
	EnvironmentConfigID    *string          `json:"environmentConfigId"`
	MCPConnectors          []string         `json:"mcpConnectors"`
	OutboundWebhooks       []webhook        `json:"outboundWebhooks"`
}

// autoSpec is one desired automation before Air ids are known.
type autoSpec struct {
	req      automation // without id, environmentConfigId, triggers
	env      string     // remote env-config name
	triggers []Trigger  // non-chain triggers
	after    []string   // upstream automation names (same environment)
	vcs      triggerVcs // applied to every trigger, by position
}

// body materializes the request with the real ids known so far; it returns how many triggers it carries.
func (a *autoSpec) body(envIDs, autoIDs map[string]string, id string) (object, int) {
	req := a.req
	req.Triggers = append([]Trigger(nil), a.triggers...)
	for _, up := range a.after {
		if uid := autoIDs[up]; uid != "" {
			req.Triggers = append(req.Triggers, chainTrigger(uid))
		}
	}
	req.TriggerVcs = make([]triggerVcs, len(req.Triggers))
	for i := range req.TriggerVcs {
		req.TriggerVcs[i] = a.vcs
	}
	if eid := envIDs[a.env]; eid != "" {
		req.EnvironmentConfigID = &eid
	}
	if id != "" {
		req.ID = &id
	}
	return toObject(req), len(req.Triggers)
}

type desired struct {
	envs  map[string]object    // env-config name -> CreateEnvConfigRequest
	autos map[string]*autoSpec // deployable automations only
	order []string             // automation names, upstreams first
	bots  map[string]object    // nil when targets.air.bots is absent
	notes []core.PlanItem      // workflow parts Air cannot express
}

func toObject(v any) object {
	b, _ := json.Marshal(v)
	var o object
	_ = json.Unmarshal(b, &o)
	return o
}

func dedupe(lists ...[]string) []string {
	seen := map[string]bool{}
	out := []string{}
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

func nodeEnvs(def core.Definition, node core.NodeSpec) []string {
	envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
	sort.Strings(envs)
	return envs
}

// parseRepo turns https://host/owner/repo(.git) or git@host:owner/repo(.git) into Air's repository shape.
func parseRepo(raw string) (repository, error) {
	scheme, host, path := "https", "", ""
	if rest, ok := strings.CutPrefix(raw, "git@"); ok && strings.Contains(rest, ":") {
		host, path, _ = strings.Cut(rest, ":")
	} else {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return repository{}, fmt.Errorf("repository url %q: want https://host/owner/repo", raw)
		}
		scheme, host, path = u.Scheme, u.Host, u.Path
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if !strings.Contains(path, "/") {
		return repository{}, fmt.Errorf("repository url %q: want owner/repo in the path", raw)
	}
	browse := scheme + "://" + host + "/" + path
	return repository{FullName: path, CloneURL: browse + ".git", BrowseURL: browse, Provider: vcskit.HostProvider(host), Host: host}, nil
}

// primaryRepo is the repo Air checks out: the writable one, else the first. Air clones that one
// only, so validateAir rejects an environment that declares any other.
func primaryRepo(envName string, env core.EnvironmentSpec) (core.RepoSpec, error) {
	if len(env.Repos) == 0 {
		return core.RepoSpec{}, fmt.Errorf("environment %q: Air needs at least one repo", envName)
	}
	if primary, ok := env.WriteRepo(); ok {
		return primary, nil
	}
	return env.Repos[0], nil
}

var networkAccess = map[string]string{"open": "UNRESTRICTED", "allowlist": "RESTRICTED", "none": "DISABLED"}

// envPassthrough are the Air-only env-config fields accepted under targets.air.environments.<env>.
var envPassthrough = map[string]bool{
	"predefinedDomainLists": true, "exposedPorts": true, "agentImage": true, "airWorkspaceImageUrl": true,
	"shallowClone": true, "teamcityBuildConfigurationId": true, "startupScriptTimeoutSeconds": true,
	"externalSecrets": true,
}

func (s *Surface) envConfig(cw *core.CompiledWorkflow, envName, defDir string) (object, error) {
	def := cw.Definition
	env := def.Factory.Environments[envName]
	primary, err := primaryRepo(envName, env)
	if err != nil {
		return nil, err
	}
	body := object{"name": def.Factory.Name + "/" + envName, "repositoryUrl": primary.URL}
	if s.cfg.ProjectID != "" {
		body["orgProjectId"] = s.cfg.ProjectID
	}
	var ext struct {
		VM string `yaml:"vm"`
	}
	if err := env.Decode(&ext); err != nil {
		return nil, fmt.Errorf("environment %q: %w", envName, err)
	}
	if ext.VM != "" {
		body["instanceTypeKey"] = ext.VM
	}
	if env.Network.Mode != "" {
		na, ok := networkAccess[env.Network.Mode]
		if !ok {
			return nil, fmt.Errorf("environment %q: network mode %q has no Air equivalent", envName, env.Network.Mode)
		}
		body["networkAccess"] = na
	}
	if allow := allowedDomains(cw, envName); len(allow) > 0 {
		body["allowedDomains"] = allow
	}
	if vars := s.variables(cw, envName, defDir); len(vars) > 0 {
		body["variables"] = vars
	}
	if extra := s.cfg.Environments[envName]; len(extra) > 0 {
		for _, k := range slices.Sorted(maps.Keys(extra)) {
			if !envPassthrough[k] {
				return nil, fmt.Errorf("surfaces.%s.environments.%s: unknown Air field %q", s.name, envName, k)
			}
			body[k] = extra[k]
		}
	}
	return toObject(body), nil
}

type envRepo struct {
	primary repository
	branch  string
	others  []additionalRepo
}

// desired compiles the definition into the env-configs, automations and bots Air should hold.
func (s *Surface) desired(cw *core.CompiledWorkflow) (desired, error) {
	def, fc := cw.Definition, cw.Definition.Factory
	rk := runtimekit.Config(def)
	prefix := fc.Name + "/"
	d := desired{envs: map[string]object{}, autos: map[string]*autoSpec{}}
	all := map[string]*autoSpec{}
	envs := slices.Sorted(maps.Keys(fc.Environments))
	repos, defRepo, hasDefRepo, err := s.compileEnvs(cw, envs, prefix, d.envs)
	if err != nil {
		return d, err
	}
	hooks := outboundWebhooks(def, s.cfg.OutboundWebhooks)
	for _, nodeName := range slices.Sorted(maps.Keys(def.Workflow.Nodes)) {
		node := def.Workflow.Nodes[nodeName]
		outDesc, _ := node.Settings["output_description"].(string)
		for _, envName := range nodeEnvs(def, node) {
			na, ok, err := s.agentOf(def, rk, envName, node)
			if err != nil {
				return d, err
			}
			if !ok {
				continue
			}
			r := repos[envName]
			extra, defDir := extraCheckouts(r, defRepo, hasDefRepo)
			primaryDir := ""
			if defDir != "" {
				primaryDir = "/workspaces/" + r.primary.repoBase()
			}
			name := fmt.Sprintf("%s%s@%s", prefix, nodeName, envName)
			a := &autoSpec{env: prefix + envName,
				vcs: triggerVcs{SourceBranch: r.branch, OutputBehaviour: string(vcskit.NodeOutput(node)), ResultsBranchPrefix: vcskit.ResultsBranchPrefix(node)},
				req: automation{Name: name, ProjectID: s.cfg.ProjectID, Prompt: nodePrompt(def, envName, nodeName, node, na.role, s.hasHeartbeat(cw, nodeName), primaryDir),
					Repository: r.primary, AdditionalRepositories: extra, Branch: r.branch, Executor: na.executor,
					OutputDescription: outDesc, MCPConnectors: na.connectors, OutboundWebhooks: hooks}}
			if na.executor == "AGENT" {
				a.req.AgentAndModel = &agentAndModel{ID: rk.ResolveModel(na.spec.Model), Name: node.Agent,
					AgentID: na.harness, ReasoningEffort: na.spec.Reasoning}
			}
			trigs, notes, err := s.nodeTriggers(cw, envName, nodeName, name)
			if err != nil {
				return d, err
			}
			a.triggers = append(a.triggers, trigs...)
			d.notes = append(d.notes, notes...)
			a.after = upstreamAutomations(cw, prefix, nodeName, envName)
			all[name] = a
		}
	}

	if len(envs) > 0 {
		t, err := scheduled(cmp.Or(s.cfg.ReconcileCron, "*/15 * * * *"), "UTC")
		if err != nil {
			return d, fmt.Errorf("surfaces.%s.reconcile_cron: %w", s.name, err)
		}
		recEnv := s.reconcileEnv(def, envs, repos)
		r := repos[recEnv]
		extra, _ := extraCheckouts(r, defRepo, hasDefRepo)
		all[prefix+"reconcile"] = &autoSpec{env: prefix + recEnv, triggers: []Trigger{t},
			vcs: triggerVcs{SourceBranch: r.branch, OutputBehaviour: string(vcskit.OutputReadOnly)},
			req: automation{Name: prefix + "reconcile", ProjectID: s.cfg.ProjectID, Prompt: reconcilePrompt(def),
				Repository: r.primary, AdditionalRepositories: extra, Branch: r.branch, Executor: "AGENT",
				AgentAndModel: &agentAndModel{ID: rk.ResolveModel(""), Name: "reconcile", AgentID: rk.Defaults.Harness},
				MCPConnectors: []string{}, OutboundWebhooks: []webhook{}}}
	}

	// An automation is deployable when it has its own trigger or an upstream that is deployable.
	for changed := true; changed; {
		changed = false
		for name, a := range all {
			if _, ok := d.autos[name]; ok {
				continue
			}
			live := len(a.triggers) > 0
			for _, up := range a.after {
				if _, ok := d.autos[up]; ok {
					live = true
				}
			}
			if live {
				d.autos[name], changed = a, true
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if _, ok := d.autos[name]; !ok {
			d.notes = append(d.notes, core.PlanItem{Action: "noop", Kind: "automation", Name: name, Detail: "skipped: no Air trigger"})
		}
	}
	d.order = upstreamsFirst(d.autos)

	if s.cfg.Bots != nil {
		if s.cfg.ProjectID == "" {
			return d, fmt.Errorf("surfaces.%s.bots needs the surface project_id", s.name)
		}
		d.bots = map[string]object{}
		for _, n := range slices.Sorted(maps.Keys(s.cfg.Bots)) {
			spec := s.cfg.Bots[n]
			body := toObject(spec)
			if body == nil {
				body = object{}
			}
			body["name"], body["projectId"] = prefix+n, s.cfg.ProjectID
			d.bots[prefix+n] = body
		}
	}
	return d, nil
}

func (s *Surface) compileEnvs(cw *core.CompiledWorkflow, envs []string, prefix string, out map[string]object) (map[string]envRepo, additionalRepo, bool, error) {
	def, fc := cw.Definition, cw.Definition.Factory
	repos := map[string]envRepo{}
	for _, envName := range envs {
		env := fc.Environments[envName]
		primary, err := primaryRepo(envName, env)
		if err != nil {
			return nil, additionalRepo{}, false, err
		}
		p, err := parseRepo(primary.URL)
		if err != nil {
			return nil, additionalRepo{}, false, fmt.Errorf("environment %q: %w", envName, err)
		}
		var others []additionalRepo
		for _, spec := range env.Repos {
			if spec.URL == primary.URL && spec.Name == primary.Name {
				continue
			}
			parsed, err := parseRepo(spec.URL)
			if err != nil {
				return nil, additionalRepo{}, false, fmt.Errorf("environment %q: %w", envName, err)
			}
			others = append(others, additionalRepo{Repository: parsed, Branch: cmp.Or(spec.Branch, "main")})
		}
		repos[envName] = envRepo{primary: p, branch: cmp.Or(primary.Branch, "main"), others: others}
	}
	defRepo, hasDefRepo := definitionRepo(def, envs, repos)
	for _, envName := range envs {
		_, defDir := extraCheckouts(repos[envName], defRepo, hasDefRepo)
		body, err := s.envConfig(cw, envName, defDir)
		if err != nil {
			return nil, additionalRepo{}, false, err
		}
		out[prefix+envName] = body
	}
	return repos, defRepo, hasDefRepo, nil
}

// reconcileEnv picks the environment for the generated reconcile automation: explicit
// reconcile_env, else an environment whose primary repo matches the definition checkout directory
// (preferring one with a tracker), else the first environment alphabetically.
func (s *Surface) reconcileEnv(def core.Definition, envs []string, repos map[string]envRepo) string {
	if s.cfg.ReconcileEnv != "" {
		return s.cfg.ReconcileEnv
	}
	if envName, ok := defRepoEnv(def, envs, repos); ok {
		return envName
	}
	return envs[0]
}

// mapEvent asks the mapper of the domain that owns kind (the tracker's and the VCS's adapter first)
// to translate it into native triggers.
func (s *Surface) mapEvent(cw *core.CompiledWorkflow, envName string, t core.CompiledTrigger, kind string) ([]Trigger, bool) {
	owner := cw.EventOwner(kind)
	if owner == "" {
		return nil, false
	}
	def := cw.Definition
	env := def.Factory.Environments[envName]
	tracker, _ := trackerkit.ParseConfig(def.Factory.Trackers[env.Tracker]) // zero when unset or invalid
	var stages, labels []string
	if node, ok := def.Workflow.Nodes[t.Node]; ok {
		stages, labels = whenStages(node.When), whenLabels(node.When)
	}
	trigs, ok := triggerkit.Map(s.reg, owner, triggerkit.Request{Event: kind, Filters: t.Filters, Stages: stages, Labels: labels, Tracker: tracker},
		triggerkit.Bound{Via: triggerkit.ViaTracker, Adapter: tracker.Adapter},
		triggerkit.Bound{Via: triggerkit.ViaVCS, Adapter: vcskit.Provider(def.Factory, env.VCS).Adapter})
	if !ok {
		return nil, false
	}
	return wire(trigs), true
}

// upstreamsFirst orders automations so each comes after the upstreams it chains on (cycles break arbitrarily).
func upstreamsFirst(autos map[string]*autoSpec) []string {
	var out []string
	seen := map[string]bool{}
	var visit func(string)
	visit = func(n string) {
		if seen[n] {
			return
		}
		seen[n] = true
		if a, ok := autos[n]; ok {
			for _, up := range a.after {
				visit(up)
			}
			out = append(out, n)
		}
	}
	for _, n := range slices.Sorted(maps.Keys(autos)) {
		visit(n)
	}
	return out
}

func stringOf(v any) string { s, _ := v.(string); return s }
