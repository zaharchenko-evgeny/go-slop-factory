package air

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"

	"cmp"
	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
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
	Host      string `json:"host,omitempty"`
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

type webhook struct {
	URL string `json:"url"`
}

type automation struct {
	ID                     *string        `json:"id"` // null creates; a real id writes a new snapshot
	Name                   string         `json:"name"`
	ProjectID              string         `json:"projectId,omitempty"`
	Prompt                 string         `json:"prompt"`
	Repository             repository     `json:"repository"`
	AdditionalRepositories []repository   `json:"additionalRepositories,omitempty"`
	Branch                 string         `json:"branch"`
	Executor               string         `json:"executor"`
	AgentAndModel          *agentAndModel `json:"agentAndModel,omitempty"`
	OutputDescription      string         `json:"outputDescription,omitempty"`
	Triggers               []Trigger      `json:"triggers"`
	TriggerVcs             []triggerVcs   `json:"triggerVcs"`
	EnvironmentConfigID    *string        `json:"environmentConfigId"`
	MCPConnectors          []string       `json:"mcpConnectors"`
	OutboundWebhooks       []webhook      `json:"outboundWebhooks"`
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

func nodeEnvs(def core.Definition, node core.NodeSpec) []string {
	envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
	sort.Strings(envs)
	return envs
}

// envRoles lists the roles of the agents whose nodes run in envName, plus its standalone roles.
func envRoles(def core.Definition, envName string) []string {
	roles := append([]string(nil), def.Factory.Environments[envName].Roles...)
	for _, n := range slices.Sorted(maps.Keys(def.Workflow.Nodes)) {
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
	provider := host
	switch {
	case strings.Contains(host, "github"):
		provider = "github"
	case strings.Contains(host, "gitlab"):
		provider = "gitlab"
	}
	browse := scheme + "://" + host + "/" + path
	return repository{FullName: path, CloneURL: browse + ".git", BrowseURL: browse, Provider: provider, Host: host}, nil
}

// splitRepos returns the writable repo (else the first) and the others.
func splitRepos(envName string, env core.EnvironmentSpec) (core.RepoSpec, []core.RepoSpec, error) {
	if len(env.Repos) == 0 {
		return core.RepoSpec{}, nil, fmt.Errorf("environment %q: Air needs at least one repo", envName)
	}
	primary, ok := env.WriteRepo()
	if !ok {
		primary = env.Repos[0]
	}
	var others []core.RepoSpec
	for _, r := range env.Repos {
		if r.Name != primary.Name || r.URL != primary.URL {
			others = append(others, r)
		}
	}
	return primary, others, nil
}

var networkAccess = map[string]string{"open": "UNRESTRICTED", "allowlist": "RESTRICTED", "none": "DISABLED"}

// envPassthrough are the Air-only env-config fields accepted under targets.air.environments.<env>.
var envPassthrough = map[string]bool{
	"predefinedDomainLists": true, "exposedPorts": true, "agentImage": true, "airWorkspaceImageUrl": true,
	"shallowClone": true, "teamcityBuildConfigurationId": true, "startupScriptTimeoutSeconds": true,
	"repositoryStartupScripts": true, "externalSecrets": true,
}

func (s *Surface) variables(def core.Definition, envName string) []object {
	specs := core.CloneMap(def.Factory.Defaults.Env)
	if specs == nil {
		specs = map[string]core.EnvVarSpec{}
	}
	for _, r := range envRoles(def, envName) {
		for k, v := range def.Factory.Roles[r].Env {
			specs[k] = v
		}
	}
	var out []object
	for _, k := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[k]
		value := cmp.Or(spec.Value, s.getenv(k))
		if value == "" && spec.Secret {
			continue // never blank a secret Air already holds
		}
		v := object{"key": k, "value": value, "isSecret": spec.Secret}
		if spec.Description != "" {
			v["description"] = spec.Description
		}
		out = append(out, v)
	}
	return out
}

func (s *Surface) envConfig(def core.Definition, envName string) (object, error) {
	env := def.Factory.Environments[envName]
	primary, others, err := splitRepos(envName, env)
	if err != nil {
		return nil, err
	}
	body := object{"name": def.Factory.Name + "/" + envName, "repositoryUrl": primary.URL}
	if s.cfg.ProjectID != "" {
		body["orgProjectId"] = s.cfg.ProjectID
	}
	if len(others) > 0 {
		var add []object
		for _, r := range others {
			e := object{"url": r.URL}
			if r.Branch != "" {
				e["ref"] = r.Branch
			}
			add = append(add, e)
		}
		body["additionalRepositories"] = add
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
	if len(env.Network.Allow) > 0 {
		allow := append([]string(nil), env.Network.Allow...)
		sort.Strings(allow)
		body["allowedDomains"] = allow
	}
	if vars := s.variables(def, envName); len(vars) > 0 {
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

// mcpBinding is the air binding of an MCP: mcps.<name>.air.
type mcpBinding struct {
	Connector string `yaml:"connector"`
}

// mcpConnectors lists the Air connector slugs of the default and role MCPs.
func mcpConnectors(def core.Definition, role string) ([]string, error) {
	out := []string{}
	for _, m := range dedupe(def.Factory.Defaults.MCPs, def.Factory.Roles[role].MCPs) {
		spec, ok := def.Factory.MCPs[m]
		if !ok {
			continue
		}
		var b mcpBinding
		if _, err := spec.DecodeBinding(Type, &b); err != nil {
			return nil, fmt.Errorf("mcps.%s.%s: %w", m, Type, err)
		}
		if b.Connector != "" {
			out = append(out, b.Connector)
		}
	}
	out = dedupe(out)
	sort.Strings(out)
	return out, nil
}

func outboundWebhooks(def core.Definition, raw []any) []webhook {
	var urls []string
	for _, w := range raw {
		switch v := w.(type) {
		case string:
			urls = append(urls, v)
		case map[string]any:
			if u, _ := v["url"].(string); u != "" {
				urls = append(urls, u)
			}
		}
	}
	n, _ := notifications.Of(def.Factory) // a malformed section already failed the notifications validate hook
	for _, name := range n.ChannelNames() {
		ch := n.Channel(name)
		// Only opted-in channels: Air posts its own envelope, not the local webhook plugin's payload.
		if t, _ := ch["type"].(string); t == "webhook" && ch["air_outbound"] == true {
			if u, _ := ch["url"].(string); u != "" {
				urls = append(urls, u)
			}
		}
	}
	out := []webhook{}
	for _, u := range dedupe(urls) {
		out = append(out, webhook{URL: u})
	}
	return out
}

func nodePrompt(def core.Definition, surface, envName, nodeName string, node core.NodeSpec) string {
	role := def.Factory.Roles[def.Factory.Agents[node.Agent].Role]
	var outcomes []string
	for _, o := range slices.Sorted(maps.Keys(node.Outcomes)) {
		outcomes = append(outcomes, o)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You run node %q of factory %q in environment %q.\n\n", nodeName, def.Factory.Name, envName)
	b.WriteString("1. Take the task id from the event that triggered this run.\n")
	fmt.Fprintf(&b, "2. Run `factory --surface %s begin --task <task id> --node %s --env %s`. If it exits non-zero, stop: the node is not eligible now.\n", surface, nodeName, envName)
	if role.Prompt != "" {
		fmt.Fprintf(&b, "3. Read %s and follow it.\n", role.Prompt)
	} else {
		b.WriteString("3. Do the work the begin output describes.\n")
	}
	if askPol, err := askkit.ResolveAskPolicy(def, envName, nodeName); err == nil && askPol.Enabled {
		fmt.Fprintf(&b, "   If you need a person's decision, run `%s` (omit `--wait` to notify without waiting). If waiting times out (exit 124), finish with outcome `%s`.\n",
			askkit.AskCommandExample(askPol, surface), askPol.FallbackOutcome)
	}
	fmt.Fprintf(&b, "4. Finish with `factory --surface %s outcome <outcome> --apply --task <task id> --node %s`", surface, nodeName)
	if len(outcomes) > 0 {
		fmt.Fprintf(&b, ", where <outcome> is one of: %s", strings.Join(outcomes, ", "))
	}
	b.WriteString(".\n")
	return b.String()
}

func reconcilePrompt(def core.Definition, surface string) string {
	return fmt.Sprintf("You are the reconcile pass of factory %q. Run `factory --surface %s tick --all`, then stop. Do not change any repository.\n", def.Factory.Name, surface)
}

// desired compiles the definition into the env-configs, automations and bots Air should hold.
func (s *Surface) desired(def core.Definition) (desired, error) {
	fc := def.Factory
	prefix := fc.Name + "/"
	d := desired{envs: map[string]object{}, autos: map[string]*autoSpec{}}
	all := map[string]*autoSpec{}

	repos := map[string]struct {
		primary repository
		others  []repository
		branch  string
	}{}
	for _, envName := range slices.Sorted(maps.Keys(fc.Environments)) {
		body, err := s.envConfig(def, envName)
		if err != nil {
			return d, err
		}
		d.envs[prefix+envName] = body
		primary, others, _ := splitRepos(envName, fc.Environments[envName])
		r := repos[envName]
		if r.primary, err = parseRepo(primary.URL); err != nil {
			return d, fmt.Errorf("environment %q: %w", envName, err)
		}
		for _, o := range others {
			or, err := parseRepo(o.URL)
			if err != nil {
				return d, fmt.Errorf("environment %q: %w", envName, err)
			}
			r.others = append(r.others, or)
		}
		r.branch = cmp.Or(primary.Branch, "main")
		repos[envName] = r
	}

	hooks := outboundWebhooks(def, s.cfg.OutboundWebhooks)
	for _, nodeName := range slices.Sorted(maps.Keys(def.Workflow.Nodes)) {
		node := def.Workflow.Nodes[nodeName]
		agent := fc.Agents[node.Agent]
		harnessName := cmp.Or(agent.Harness, fc.Defaults.Harness)
		if agent.Harness != core.HarnessHuman && (harnessName == "shell" || harnessName == "command") {
			return d, fmt.Errorf("node %q uses harness %q which is not supported on Air surface %q", nodeName, harnessName, s.name)
		}
		executor := "AGENT"
		if agent.Harness == core.HarnessHuman {
			if !s.cfg.HumanAutomations {
				continue
			}
			executor = "HUMAN"
		}
		connectors, err := mcpConnectors(def, agent.Role)
		if err != nil {
			return d, err
		}
		outDesc, _ := node.Settings["output_description"].(string)
		for _, envName := range nodeEnvs(def, node) {
			r := repos[envName]
			name := fmt.Sprintf("%s%s@%s", prefix, nodeName, envName)
			a := &autoSpec{env: prefix + envName,
				vcs: triggerVcs{SourceBranch: r.branch, OutputBehaviour: string(vcskit.NodeOutput(node)), ResultsBranchPrefix: vcskit.ResultsBranchPrefix(node)},
				req: automation{Name: name, ProjectID: s.cfg.ProjectID, Prompt: nodePrompt(def, s.name, envName, nodeName, node),
					Repository: r.primary, AdditionalRepositories: r.others, Branch: r.branch, Executor: executor,
					OutputDescription: outDesc, MCPConnectors: connectors, OutboundWebhooks: hooks}}
			if executor == "AGENT" {
				a.req.AgentAndModel = &agentAndModel{ID: fc.ResolveModel(agent.Model), Name: node.Agent,
					AgentID: cmp.Or(agent.Harness, fc.Defaults.Harness), ReasoningEffort: agent.Reasoning}
			}
			webhookTrig := node.Webhook != ""
			for _, ev := range node.On {
				switch ev {
				case core.EventWebhook:
					webhookTrig = true
					continue
				case core.EventScheduleTick:
					continue // served by node.Schedule
				}
				trigs, ok := s.mapEvent(def, envName, node, ev)
				if !ok {
					d.notes = append(d.notes, core.PlanItem{Action: "noop", Kind: "trigger", Name: name,
						Detail: fmt.Sprintf("event %q has no Air trigger: the reconcile automation serves it", ev)})
					continue
				}
				a.triggers = append(a.triggers, trigs...)
			}
			if node.Schedule != "" {
				t, err := scheduled(s.reg, node.Schedule, node.Timezone)
				if err != nil {
					return d, fmt.Errorf("node %q: %w", nodeName, err)
				}
				a.triggers = append(a.triggers, t)
			}
			if webhookTrig {
				a.triggers = append(a.triggers, Trigger{TriggerType: "WEBHOOK"})
			}
			for _, up := range node.After {
				a.after = append(a.after, fmt.Sprintf("%s%s@%s", prefix, up, envName))
			}
			all[name] = a
		}
	}

	if envs := slices.Sorted(maps.Keys(fc.Environments)); len(envs) > 0 {
		cron := cmp.Or(s.cfg.ReconcileCron, "*/15 * * * *")
		t, err := scheduled(s.reg, cron, "UTC")
		if err != nil {
			return d, fmt.Errorf("surfaces.%s.reconcile_cron: %w", s.name, err)
		}
		r := repos[envs[0]]
		all[prefix+"reconcile"] = &autoSpec{env: prefix + envs[0], triggers: []Trigger{t},
			vcs: triggerVcs{SourceBranch: r.branch, OutputBehaviour: string(vcskit.OutputReadOnly)},
			req: automation{Name: prefix + "reconcile", ProjectID: s.cfg.ProjectID, Prompt: reconcilePrompt(def, s.name),
				Repository: r.primary, Branch: r.branch, Executor: "AGENT",
				AgentAndModel: &agentAndModel{ID: fc.ResolveModel(""), Name: "reconcile", AgentID: fc.Defaults.Harness},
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

// mapEvent asks the tracker's mapper, then the VCS's mapper, to translate one workflow event.
func (s *Surface) mapEvent(def core.Definition, envName string, node core.NodeSpec, ev string) ([]Trigger, bool) {
	env := def.Factory.Environments[envName]
	tracker, _ := trackerkit.ParseConfig(def.Factory.Trackers[env.Tracker]) // zero when unset or invalid
	vcs := vcskit.Provider(def.Factory, env.VCS).Adapter
	if vcs == "" {
		if primary, _, err := splitRepos(envName, env); err == nil {
			r, _ := parseRepo(primary.URL) // zero on error
			vcs = r.Provider
		}
	}
	for _, c := range []struct{ via, adapter string }{
		{"tracker", strings.TrimSuffix(tracker.Adapter, "-issues")}, {"vcs", vcs},
	} {
		if c.adapter == "" {
			continue
		}
		fn, ok := core.LookupSlot[TriggerMapper](s.reg, TriggerMapperSlot, c.adapter)
		if !ok {
			continue
		}
		if trigs, ok := fn(TriggerRequest{Event: ev, Spec: node, Via: c.via, Tracker: tracker}); ok {
			return trigs, true
		}
	}
	return nil, false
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

// ---- diffing against what Air returns ----

// subset reports whether every field of want is present and equal in have. Air adds ids, timestamps
// and defaults of its own, so only the fields the factory sets are compared.
// shortcut: a field dropped from the definition is not detected as a change; it clears on the next real update.
func subset(want, have any) bool {
	switch w := want.(type) {
	case nil:
		return true
	case map[string]any:
		h, _ := have.(map[string]any)
		for k, wv := range w {
			if !subset(wv, h[k]) {
				return false
			}
		}
		return true
	case []any:
		h, _ := have.([]any)
		if len(w) != len(h) {
			return false
		}
		for i := range w {
			if !subset(w[i], h[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(want, have)
}

// comparable drops what Air never echoes back: the request id and secret values (masked on read).
func comparable(want object) object {
	out := core.CloneMap(want)
	delete(out, "id")
	if vars, ok := out["variables"].([]any); ok {
		masked := make([]any, len(vars))
		for i, v := range vars {
			m := core.CloneMap(v.(map[string]any))
			if m["isSecret"] == true {
				delete(m, "value")
			}
			masked[i] = m
		}
		out["variables"] = masked
	}
	return out
}

func changedKeys(want, have object) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if !subset(want[k], have[k]) {
			out = append(out, k)
		}
	}
	return "changed: " + strings.Join(out, ", ")
}

func diffItems(kind string, want, have map[string]object) []core.PlanItem {
	names := map[string]bool{}
	for n := range want {
		names[n] = true
	}
	for n := range have {
		names[n] = true
	}
	var items []core.PlanItem
	for _, n := range slices.Sorted(maps.Keys(names)) {
		w, wok := want[n]
		h, hok := have[n]
		switch {
		case wok && !hok:
			items = append(items, core.PlanItem{Action: "create", Kind: kind, Name: n})
		case !wok:
			items = append(items, core.PlanItem{Action: "delete", Kind: kind, Name: n})
		case !subset(comparable(w), h):
			items = append(items, core.PlanItem{Action: "update", Kind: kind, Name: n, Detail: changedKeys(comparable(w), h)})
		default:
			items = append(items, core.PlanItem{Action: "noop", Kind: kind, Name: n})
		}
	}
	return items
}
