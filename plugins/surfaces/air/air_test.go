package air_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/agents"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/localgit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/markdown"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/surfaces/air"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

type obj = map[string]any

const (
	envBase  = "/air-backend"
	autoBase = "/air-automations-backend/api/v1"
	gwBase   = "/air-automations-gateway/api/v1"
)

// fakeAirBlocks implements the env-configs, automations-backend and automations-gateway contracts
// and rejects any request whose wire shape the real services would not accept.
type fakeAirBlocks struct {
	mu                sync.Mutex
	tokens            map[string]string // base path -> bearer token
	envs              map[string]obj    // id -> env-config
	autos             map[string]obj    // automationId -> automation
	bots              map[string]obj
	notifications     map[string]obj // snapshotId -> body
	stopped           []string
	runs              []obj
	requests          []string // "METHOD path"
	posts             map[string]int
	next              int
	pageSize          int    // caps a list page, mimicking Air's server-side page limit
	failOn            string // "METHOD path" answered with 500
	realReadShape     bool   // mimic Air list omitting vars, GET splitting secrets, lowercased org, trimmed prompts
	transientPause403 int    // number of initial PATCH /automations/{id} calls to answer with 403
}

func newFake() *fakeAirBlocks {
	return &fakeAirBlocks{
		tokens: map[string]string{envBase: "tok", autoBase: "tok", gwBase: "tok"},
		envs:   map[string]obj{}, autos: map[string]obj{}, bots: map[string]obj{},
		notifications: map[string]obj{}, posts: map[string]int{},
	}
}

var (
	automationKeys = set("id", "name", "projectId", "prompt", "repository", "additionalRepositories", "branch", "executor",
		"agentAndModel", "outputDescription", "triggers", "triggerVcs", "environmentConfigId", "mcpConnectors", "outboundWebhooks")
	envKeys = set("name", "orgProjectId", "repositoryUrl", "additionalRepositories", "instanceTypeKey", "networkAccess",
		"allowedDomains", "variables", "predefinedDomainLists", "exposedPorts", "agentImage", "airWorkspaceImageUrl",
		"shallowClone", "teamcityBuildConfigurationId", "startupScriptTimeoutSeconds", "repositoryStartupScripts", "externalSecrets",
		"serviceHost", "organization", "repositoryName")
	outputs = set("read-only", "push-to-source", "push-to-new-branch", "create-pr", "as-instructed")
)

func set(ks ...string) map[string]bool {
	m := map[string]bool{}
	for _, k := range ks {
		m[k] = true
	}
	return m
}

func (f *fakeAirBlocks) id(prefix string) string {
	f.next++
	return fmt.Sprintf("%s-%d", prefix, f.next)
}

func checkKeys(body obj, allowed map[string]bool) error {
	for k := range body {
		if !allowed[k] {
			return fmt.Errorf("unknown field %q", k)
		}
	}
	return nil
}

func checkAutomation(b obj) error {
	if err := checkKeys(b, automationKeys); err != nil {
		return err
	}
	for _, k := range []string{"id", "environmentConfigId"} {
		if _, ok := b[k]; !ok {
			return fmt.Errorf("%s must be present (null allowed)", k)
		}
	}
	for _, k := range []string{"mcpConnectors", "outboundWebhooks"} {
		if _, ok := b[k].([]any); !ok {
			return fmt.Errorf("%s must be a JSON array, got %T", k, b[k])
		}
	}
	if b["name"] == "" || b["prompt"] == "" || b["branch"] == "" {
		return fmt.Errorf("name, prompt and branch are required")
	}
	repo, _ := b["repository"].(obj)
	for _, k := range []string{"fullName", "cloneUrl", "browseUrl", "provider"} {
		if repo[k] == nil {
			return fmt.Errorf("repository.%s is required", k)
		}
	}
	if ex := b["executor"]; ex != "AGENT" && ex != "HUMAN" {
		return fmt.Errorf("executor %v", ex)
	}
	add, _ := b["additionalRepositories"].([]any)
	for _, a := range add {
		o, _ := a.(obj)
		repo, _ := o["repository"].(obj)
		if o["branch"] == nil || repo["fullName"] == nil || repo["cloneUrl"] == nil {
			return fmt.Errorf("additionalRepositories entries need repository {fullName, cloneUrl} and branch: %v", a)
		}
	}
	trigs, _ := b["triggers"].([]any)
	vcs, _ := b["triggerVcs"].([]any)
	if len(trigs) == 0 || len(trigs) != len(vcs) {
		return fmt.Errorf("triggers (%d) and triggerVcs (%d) pair by position and need at least one", len(trigs), len(vcs))
	}
	for _, t := range trigs {
		t := t.(obj)
		switch t["triggerType"] {
		case "SCHEDULED":
			if t["cronExpression"] == nil || t["timezone"] == nil {
				return fmt.Errorf("SCHEDULED needs cronExpression and timezone")
			}
		case "WEBHOOK":
		case "EVENT":
			if t["source"] == nil || t["eventType"] == nil {
				return fmt.Errorf("EVENT needs source and eventType")
			}
		default:
			return fmt.Errorf("triggerType %v", t["triggerType"])
		}
	}
	for _, v := range vcs {
		if o, ok := v.(obj)["outputBehaviour"]; ok && !outputs[o.(string)] {
			return fmt.Errorf("outputBehaviour %v", o)
		}
	}
	return nil
}

// envReadShape is what Air returns for an env-config: no repositoryUrl, the repo split into
// serviceHost, organization and repositoryName.
func envReadShape(body obj) obj {
	e := core.CloneMap(body)
	raw, _ := e["repositoryUrl"].(string)
	if raw == "" {
		return e
	}
	delete(e, "repositoryUrl")
	u, err := url.Parse(raw)
	if err != nil {
		return e
	}
	path := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	org, name, _ := strings.Cut(path, "/")
	e["serviceHost"], e["organization"], e["repositoryName"] = u.Host, org, name
	return e
}

func (f *fakeAirBlocks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var base string
	for _, b := range []string{envBase, autoBase, gwBase} {
		if strings.HasPrefix(r.URL.Path, b+"/") {
			base = b
		}
	}
	if base == "" {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.tokens[base] {
		http.Error(w, "bad token", http.StatusUnauthorized)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, base)
	f.requests = append(f.requests, r.Method+" "+base+path)
	if f.failOn == r.Method+" "+base+path {
		http.Error(w, "boom", http.StatusInternalServerError)
		return
	}
	var body obj
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	reply := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	bad := func(err error) { http.Error(w, err.Error(), http.StatusBadRequest) }
	parts := strings.Split(strings.Trim(path, "/"), "/")
	route := r.Method + " " + base + " " + parts[0]

	switch {
	// ---- env-configs ----
	case route == "GET "+envBase+" env-configs" && len(parts) == 1:
		if r.URL.Query().Get("orgProjectId") != "p1" {
			bad(fmt.Errorf("orgProjectId=%q", r.URL.Query().Get("orgProjectId")))
			return
		}
		out := []obj{}
		for _, e := range f.envs {
			masked := f.maskEnv(e)
			if f.realReadShape {
				delete(masked, "variables")
				delete(masked, "secrets")
			}
			out = append(out, masked)
		}
		sort.Slice(out, func(i, j int) bool { return fmt.Sprint(out[i]["name"]) < fmt.Sprint(out[j]["name"]) })
		from, to, next, more, err := f.listPage(r, len(out))
		if err != nil {
			bad(err)
			return
		}
		reply(200, obj{"envConfigs": out[from:to], "nextCursor": next, "hasMore": more})
	case route == "GET "+envBase+" env-configs" && len(parts) == 2:
		e, ok := f.envs[parts[1]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		reply(200, f.maskEnv(e))
	case route == "POST "+envBase+" env-configs":
		if err := checkKeys(body, envKeys); err != nil {
			bad(err)
			return
		}
		if body["name"] == nil || body["repositoryUrl"] == nil {
			bad(fmt.Errorf("name and repositoryUrl are required"))
			return
		}
		if na, ok := body["networkAccess"]; ok && !set("UNRESTRICTED", "RESTRICTED", "DISABLED")[na.(string)] {
			bad(fmt.Errorf("networkAccess %v", na))
			return
		}
		body["id"] = f.id("env")
		body["createdAt"] = "2026-12-08T00:00:00Z"
		stored := envReadShape(body)
		f.envs[stored["id"].(string)] = stored
		reply(201, stored)
	case route == "PATCH "+envBase+" env-configs" && len(parts) == 2:
		e, ok := f.envs[parts[1]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if body["repositoryUrl"] != nil || body["orgProjectId"] != nil {
			bad(fmt.Errorf("PATCH /env-configs/{id} rejects repositoryUrl and orgProjectId"))
			return
		}
		if err := checkKeys(body, envKeys); err != nil {
			bad(err)
			return
		}
		merged := core.CloneMap(e)
		for k, v := range body {
			merged[k] = v
		}
		stored := envReadShape(merged)
		f.envs[parts[1]] = stored
		reply(200, stored)
	case route == "DELETE "+envBase+" env-configs" && len(parts) == 2:
		delete(f.envs, parts[1])
		w.WriteHeader(http.StatusNoContent)

	// ---- automations-backend ----
	case route == "GET "+autoBase+" automations" && len(parts) == 3 && parts[1] == "project":
		if parts[2] != "p1" {
			bad(fmt.Errorf("project %q", parts[2]))
			return
		}
		out := []obj{}
		for _, a := range f.autos {
			out = append(out, a)
		}
		sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) < out[j]["name"].(string) })
		from, to, next, more, err := f.listPage(r, len(out))
		if err != nil {
			bad(err)
			return
		}
		reply(200, obj{"automations": out[from:to], "nextCursor": next, "hasMore": more})
	case route == "POST "+autoBase+" automations" && len(parts) == 1:
		if err := checkAutomation(body); err != nil {
			bad(err)
			return
		}
		f.posts[body["name"].(string)]++
		id, _ := body["id"].(string)
		paused := false // Air creates automations active
		if id == "" {
			id = f.id("auto")
		} else if prev, ok := f.autos[id]; !ok {
			http.Error(w, "Only the automation creator can modify this automation", http.StatusForbidden)
			return
		} else {
			paused = prev["paused"].(bool)
		}
		a := core.CloneMap(body)
		delete(a, "id")
		if f.realReadShape {
			if p, ok := a["prompt"].(string); ok {
				a["prompt"] = strings.TrimRight(p, "\n")
			}
		}
		a["automationId"], a["paused"], a["automationSnapshotId"], a["orgId"] = id, paused, f.id("snap"), "org1"
		for _, t := range a["triggers"].([]any) { // Air echoes triggers with ids of its own
			t.(obj)["id"] = f.id("trig")
		}
		f.autos[id] = a
		reply(201, a)
	case route == "PATCH "+autoBase+" automations" && len(parts) == 2:
		if f.transientPause403 > 0 {
			f.transientPause403--
			http.Error(w, "You do not have access to this automation", http.StatusForbidden)
			return
		}
		a, ok := f.autos[parts[1]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		p, isBool := body["paused"].(bool)
		if len(body) != 1 || !isBool {
			bad(fmt.Errorf("PATCH takes only {\"paused\": bool}, got %v", body))
			return
		}
		a["paused"] = p
		reply(200, a)
	case route == "DELETE "+autoBase+" automations" && len(parts) == 2:
		if _, ok := f.autos[parts[1]]; !ok {
			http.NotFound(w, r)
			return
		}
		delete(f.autos, parts[1])
		w.WriteHeader(http.StatusNoContent)
	case route == "POST "+autoBase+" automations" && len(parts) == 4 && parts[1] == "runs" && parts[3] == "stop":
		f.stopped = append(f.stopped, parts[2])
		w.WriteHeader(http.StatusNoContent)
	case route == "PUT "+autoBase+" notifications" && len(parts) == 2:
		cfg, _ := body["config"].(obj)
		if body["type"] != "SLACK" || (cfg["channelId"] == nil && cfg["userId"] == nil) {
			bad(fmt.Errorf("notification %v", body))
			return
		}
		f.notifications[parts[1]] = body
		reply(200, body)
	case route == "GET "+autoBase+" bots" && len(parts) == 3 && parts[1] == "project":
		out := []obj{}
		for _, b := range f.bots {
			out = append(out, b)
		}
		sort.Slice(out, func(i, j int) bool { return fmt.Sprint(out[i]["name"]) < fmt.Sprint(out[j]["name"]) })
		from, to, next, more, err := f.listPage(r, len(out))
		if err != nil {
			bad(err)
			return
		}
		reply(200, obj{"bots": out[from:to], "nextCursor": next, "hasMore": more})
	case route == "POST "+autoBase+" bots" && len(parts) == 1:
		body["botId"] = f.id("bot")
		f.bots[body["botId"].(string)] = body
		reply(201, body)
	case route == "PUT "+autoBase+" bots" && len(parts) == 2:
		if _, ok := f.bots[parts[1]]; !ok {
			http.NotFound(w, r)
			return
		}
		body["botId"] = parts[1]
		f.bots[parts[1]] = body
		reply(200, body)
	case route == "DELETE "+autoBase+" bots" && len(parts) == 2:
		delete(f.bots, parts[1])
		w.WriteHeader(http.StatusNoContent)

	// ---- automations-gateway ----
	case route == "POST "+gwBase+" automations" && len(parts) == 2:
		if _, ok := f.autos[parts[1]]; !ok {
			http.NotFound(w, r)
			return
		}
		if !outputs[fmt.Sprint(body["outputBehaviour"])] {
			bad(fmt.Errorf("outputBehaviour is required"))
			return
		}
		body["automationId"] = parts[1]
		f.runs = append(f.runs, body)
		reply(202, obj{"runId": f.id("run"), "statusUrl": "https://air/runs/x"})
	default:
		http.NotFound(w, r)
	}
}

// listPage serves the request's page of n ordered items and the envelope's paging fields.
func (f *fakeAirBlocks) listPage(r *http.Request, n int) (from, to int, next string, more bool, err error) {
	q := r.URL.Query()
	if q.Get("limit") != "100" {
		return 0, 0, "", false, fmt.Errorf("limit=%q", q.Get("limit"))
	}
	limit := 100
	if f.pageSize > 0 {
		limit = f.pageSize
	}
	if c := q.Get("cursor"); c != "" {
		if from, err = strconv.Atoi(c); err != nil || from < 0 || from > n {
			return 0, 0, "", false, fmt.Errorf("cursor=%q", c)
		}
	}
	if to = min(from+limit, n); to < n {
		return from, to, strconv.Itoa(to), true, nil
	}
	return from, n, "", false, nil
}
func (f *fakeAirBlocks) auto(name string) obj {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.autos {
		if a["name"] == name {
			return a
		}
	}
	return nil
}

func (f *fakeAirBlocks) env(name string) obj {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.envs {
		if e["name"] == name {
			return e
		}
	}
	return nil
}

func (f *fakeAirBlocks) autoNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, a := range f.autos {
		out = append(out, a["name"].(string))
	}
	sort.Strings(out)
	return out
}

func (f *fakeAirBlocks) mutations() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if !strings.HasPrefix(r, "GET") {
			n++
		}
	}
	return n
}

func (f *fakeAirBlocks) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

type recordingTracker struct {
	core.Tracker
	stages *[][]string
	mu     *sync.Mutex
}

func (r recordingTracker) EnsureStages(ctx context.Context, stages []string) error {
	r.mu.Lock()
	*r.stages = append(*r.stages, stages)
	r.mu.Unlock()
	return r.Tracker.EnsureStages(ctx, stages)
}

type nopHandler struct{}

func (nopHandler) Name() string                             { return "notifications" }
func (nopHandler) Kinds() []string                          { return []string{"notify"} }
func (nopHandler) Apply(context.Context, core.Effect) error { return nil }

type env struct {
	t      *testing.T
	fake   *fakeAirBlocks
	srv    *httptest.Server
	def    core.Definition
	reg    *core.Registry
	surf   *air.Surface
	stages *[][]string
	mu     *sync.Mutex
	tasks  string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	for _, k := range []string{"AIR_API_URL", "AIR_EVENT_KIND", "AIR_SESSION", "AIR_GATEWAY_INVOKE", "AIR_BACKEND_TOKEN", "AIR_AUTOMATIONS_TOKEN", "AIR_GATEWAY_TOKEN",
		"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "")
	}
	t.Setenv("AIR_API_TOKEN", "tok")
	t.Setenv("API_KEY", "s3cret")
	fake := newFake()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	e := &env{t: t, fake: fake, srv: srv, stages: &[][]string{}, mu: &sync.Mutex{}, tasks: filepath.Join(t.TempDir(), "tasks")}
	e.def = core.Definition{Dir: t.TempDir(),
		Factory: runtimekit.Set(core.FactoryConfig{Name: "fx", Trackers: map[string]core.ProviderConfig{"tasks": {Adapter: "github-issues", Config: map[string]any{"path": e.tasks, "label_prefix": "stage:"}}}, Environments: map[string]core.EnvironmentSpec{
			"main": {Tracker: "tasks", VCS: "code", Config: map[string]any{"vm": "large"},
				Repos:   []core.RepoSpec{{Name: "app", URL: "https://github.com/acme/app.git", Branch: "main", Write: true}},
				Network: core.NetworkPolicy{Mode: "allowlist", Allow: []string{"proxy.golang.org", "github.com"}}},
		}, Config: map[string]any{"vcs": map[string]any{"code": map[string]any{"adapter": "local-git", "base_dir": t.TempDir()}}, notifications.Section: notifications.Config{Channels: map[string]map[string]any{
			"ops":   {"type": "webhook", "url": "https://hooks/local-only"},
			"relay": {"url": "https://hooks/c", "air": map[string]any{"outbound_webhook": true}},
		}}}, Surfaces: map[string]core.SurfaceConfig{"air": {Type: "air", Config: map[string]any{
			"project_id":        "p1",
			"reconcile_cron":    "*/5 * * * *",
			"outbound_webhooks": []any{"https://hooks/a", map[string]any{"url": "https://hooks/b"}},
			"environments":      map[string]any{"main": map[string]any{"exposedPorts": []any{8080}, "agentImage": "img:1"}},
			"extra":             map[string]any{"base_url": srv.URL, "token_cmd": "none"},
		}}}}, runtimekit.Declared{Defaults: runtimekit.DefaultsConfig{Harness: "claude", Model: "fast", MCPs: []string{"slack"},
			Env: map[string]runtimekit.EnvVarSpec{"LOG_LEVEL": {Value: "debug"}, "API_KEY": {Secret: true, Description: "api"}, "UNSET_SECRET": {Secret: true}}}, Models: map[string]string{"fast": "model-fast-1"}, MCPs: map[string]runtimekit.MCPSpec{
			"gh":    {Bindings: map[string]any{"air": map[string]any{"connector": "github"}}, ReadOnly: true},
			"slack": {Bindings: map[string]any{"air": map[string]any{"connector": "slack"}}},
			"local": {Local: &runtimekit.LocalMCPBinding{Command: "x"}},
		}, Roles: map[string]runtimekit.RoleSpec{
			"dev":      {Prompt: "roles/dev/role.md"},
			"reviewer": {},
		}, Agents: map[string]runtimekit.AgentSpec{
			"dev":      {Role: "dev", Model: "fast", Harness: "claude", Reasoning: "high", MCPs: []string{"gh", "local", "slack"}, Env: map[string]runtimekit.EnvVarSpec{"GOFLAGS": {Value: "-mod=mod"}}},
			"reviewer": {Role: "reviewer", Harness: "codex"},
			"human":    {Harness: "human"},
		}}),
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}, Waiting: map[string]core.WaitingStageSpec{"in-review": {Wait: "false"}},
				Working: map[string]core.WorkingStageSpec{"todo": {Node: "dev", Timeout: "1h"}}},
			Rules: []core.RawRule{{ID: "tag", On: []string{core.EventStageChanged}, When: "task.stage == 'todo'",
				Do: []map[string]any{{"label.set": "seen"}}}},
			Nodes: map[string]core.NodeSpec{
				"dev": {Agent: "dev", On: []string{core.EventStageChanged}, Config: map[string]any{"schedule": "0 * * * *", "timezone": "Europe/Berlin", "output": "push-to-new-branch", "results_branch_prefix": "factory/"},
					When:     "task.stage == 'todo'",
					Settings: map[string]any{"output_description": "A branch with the change"}},
				"review": {Agent: "reviewer", On: []string{vcs.EventPRPush}, Config: map[string]any{"output": "read-only"}, Filters: map[string]string{"is_pr_draft": "false"}},
				"triage": {Agent: "human", On: []string{trackerkit.EventLabelAdded}, Filters: map[string]string{"label": "needs-human"}},
			},
		},
	}
	writeRoles(t, e.def.Dir)
	e.reg = core.NewRegistry()
	for _, p := range []core.Plugin{trackerkit.Plugin(), triggerkit.Plugin(), vcs.Plugin(), localgit.Plugin(), runtimekit.Plugin(), markdown.Plugin(), agents.Plugin(), none.Plugin(), air.Plugin()} {
		if err := e.reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, adapter := range []string{"github-issues", "local-git"} { // stand-ins for the hosting plugin's mappers
		for _, domain := range []string{core.DomainCore, trackerkit.DomainName, vcs.ExtensionName} {
			triggerkit.Register(e.reg, domain, adapter, hostMapper)
		}
	}
	e.reg.RegisterEffectHandler("notifications", func(string, map[string]any) (core.EffectHandler, error) { return nopHandler{}, nil })
	if err := e.reg.Register(sectionPlugin{}); err != nil {
		t.Fatal(err)
	}
	e.reg.RegisterTracker("github-issues", func(name string, pc core.ProviderConfig) (core.Tracker, error) {
		cfg, err := trackerkit.ParseConfig(pc)
		if err != nil {
			return nil, err
		}
		tr, err := markdown.New(name, cfg)
		if err != nil {
			return nil, err
		}
		return recordingTracker{Tracker: tr, stages: e.stages, mu: e.mu}, nil
	})
	e.surf = e.newSurface()
	return e
}

func (e *env) newSurface() *air.Surface {
	s, err := air.New("air", e.def.Factory.Surfaces["air"], e.reg)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *env) apply() {
	e.t.Helper()
	e.surf = e.newSurface()
	if err := e.surf.Apply(context.Background(), e.def, core.Plan{}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) writeTask(id, stage string) core.TaskRef {
	e.t.Helper()
	if err := os.MkdirAll(e.tasks, 0o755); err != nil {
		e.t.Fatal(err)
	}
	body := fmt.Sprintf("---\nid: %s\ntitle: Do it\nstage: %s\n---\n\nbody\n", id, stage)
	if err := os.WriteFile(filepath.Join(e.tasks, id+".md"), []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
	return core.TaskRef{Tracker: "tasks", ID: id}
}

func actions(p core.Plan, kind string) map[string]string {
	out := map[string]string{}
	for _, it := range p.Items {
		if it.Kind == kind {
			out[it.Name] = it.Action
		}
	}
	return out
}

// js round-trips v through JSON so it compares equal to what the fake stored.
func js(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func strip(v any, key string) any {
	switch t := v.(type) {
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = strip(x, key)
		}
		return out
	case obj:
		out := obj{}
		for k, x := range t {
			if k != key {
				out[k] = strip(x, key)
			}
		}
		return out
	}
	return v
}

var wantAutomations = []string{"fx/dev@main", "fx/reconcile", "fx/review@main"}

func TestPlanFromEmptyAir(t *testing.T) {
	e := newEnv(t)
	plan, err := e.surf.Plan(context.Background(), e.def)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan, "environment"); !reflect.DeepEqual(got, map[string]string{"fx/main": "create"}) {
		t.Fatalf("environments = %v", got)
	}
	want := map[string]string{}
	for _, n := range wantAutomations {
		want[n] = "create"
	}
	if got := actions(plan, "automation"); !reflect.DeepEqual(got, want) {
		t.Fatalf("automations = %v (human nodes are skipped by default)", got)
	}
	if got := actions(plan, "tracker-stages"); got["tasks"] != "update" {
		t.Fatalf("stages = %v", got)
	}
	if e.fake.mutations() != 0 {
		t.Fatal("Plan must not mutate Air")
	}
}

func TestApplySendsRealWireShapes(t *testing.T) {
	e := newEnv(t)
	e.apply()

	envCfg := e.fake.env("fx/main")
	if envCfg == nil {
		t.Fatal("env-config fx/main not created")
	}
	wantEnv := obj{
		"name": "fx/main", "orgProjectId": "p1",
		"serviceHost": "github.com", "organization": "acme", "repositoryName": "app",
		"instanceTypeKey": "large", "networkAccess": "RESTRICTED",
		"allowedDomains": []any{"github.com", "proxy.golang.org"},
		"variables": []any{
			obj{"key": "API_KEY", "value": "s3cret", "isSecret": true, "description": "api"},
			obj{"key": "FACTORY_ENV", "value": "main", "isSecret": false},
			obj{"key": "FACTORY_SURFACE", "value": "air", "isSecret": false},
			obj{"key": "GOFLAGS", "value": "-mod=mod", "isSecret": false},
			obj{"key": "LOG_LEVEL", "value": "debug", "isSecret": false},
			obj{"key": "UNSET_SECRET", "value": "unset", "isSecret": true},
		},
		"exposedPorts": []any{float64(8080)}, "agentImage": "img:1",
	}
	for k, v := range wantEnv {
		if !reflect.DeepEqual(envCfg[k], v) {
			t.Errorf("env-config %s = %#v, want %#v", k, envCfg[k], v)
		}
	}
	if _, ok := envCfg["repositoryUrl"]; ok {
		t.Errorf("env-config stores repositoryUrl %v; Air returns serviceHost/organization/repositoryName", envCfg["repositoryUrl"])
	}

	dev := e.fake.auto("fx/dev@main")
	if dev == nil {
		t.Fatalf("automations = %v", e.fake.autoNames())
	}
	if dev["environmentConfigId"] != envCfg["id"] {
		t.Errorf("environmentConfigId = %v, want the real env-config id %v", dev["environmentConfigId"], envCfg["id"])
	}
	wantDev := obj{
		"projectId": "p1", "branch": "main", "executor": "AGENT", "outputDescription": "A branch with the change",
		"repository":       obj{"fullName": "acme/app", "cloneUrl": "https://github.com/acme/app.git", "browseUrl": "https://github.com/acme/app", "provider": "github"},
		"agentAndModel":    obj{"id": "model-fast-1", "name": "dev", "isDefault": false, "agentId": "claude", "reasoningEffort": "high"},
		"mcpConnectors":    []any{"github", "slack"},
		"outboundWebhooks": []any{obj{"url": "https://hooks/a"}, obj{"url": "https://hooks/b"}, obj{"url": "https://hooks/c"}},
		"triggers": []any{
			obj{"triggerType": "EVENT", "source": "github", "eventType": "issues.labeled", "filters": obj{"label": "stage:"}},
			obj{"triggerType": "SCHEDULED", "cronExpression": "0 * * * *", "timezone": "Europe/Berlin"},
		},
		"triggerVcs": js([]obj{
			{"sourceBranch": "main", "outputBehaviour": "push-to-new-branch", "resultsBranchPrefix": "factory/"},
			{"sourceBranch": "main", "outputBehaviour": "push-to-new-branch", "resultsBranchPrefix": "factory/"},
		}),
	}
	for k, v := range wantDev {
		got := dev[k]
		if k == "triggers" {
			got = strip(got, "id")
		}
		if !reflect.DeepEqual(got, v) {
			t.Errorf("dev %s = %#v, want %#v", k, got, v)
		}
	}
	prompt := dev["prompt"].(string)
	if strings.Contains(prompt, "{{") {
		t.Errorf("prompt carries a raw include:\n%s", prompt)
	}
	for _, want := range []string{"`FACTORY_NODE=dev FACTORY_TASK=<id> factory begin`", "## Role\n\nYou are the developer.\nShared rules.\n",
		"`FACTORY_NODE=dev FACTORY_TASK=<id> FACTORY_STAGE=<launch_stage> factory outcome <outcome> [flags]`"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}

	review := e.fake.auto("fx/review@main")
	if got := strip(review["triggers"], "id"); !reflect.DeepEqual(got, []any{obj{"triggerType": "EVENT", "source": "github", "eventType": "pull_request.synchronize", "filters": obj{"is_pr_draft": "false"}}}) {
		t.Errorf("review triggers = %v", got)
	}
	if p := review["prompt"].(string); !strings.Contains(p, "## Role\n\nYou are the reviewer.\n") {
		t.Errorf("review prompt lacks the role at the default path:\n%s", p)
	}
	if got := review["agentAndModel"].(obj); got["agentId"] != "codex" || got["id"] != "model-fast-1" {
		t.Errorf("review agent = %v (model falls back to defaults.model)", got)
	}
	rec := e.fake.auto("fx/reconcile")
	if got := strip(rec["triggers"], "id"); !reflect.DeepEqual(got, []any{obj{"triggerType": "SCHEDULED", "cronExpression": "*/5 * * * *", "timezone": "UTC"}}) {
		t.Errorf("reconcile triggers = %v", got)
	}
	if rec["triggerVcs"].([]any)[0].(obj)["outputBehaviour"] != "as-instructed" || !strings.Contains(rec["prompt"].(string), "tick --all") {
		t.Errorf("reconcile = %v", rec)
	}
	for _, n := range wantAutomations {
		if e.fake.auto(n)["paused"] != true {
			t.Errorf("%s must be paused after deploy", n)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(*e.stages) != 1 || !reflect.DeepEqual((*e.stages)[0], []string{"done", "in-review", "todo"}) {
		t.Fatalf("EnsureStages calls = %v", *e.stages)
	}
}

func TestPlanAfterApplyIsNoopAndApplyIdempotent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.apply()
	before := e.fake.mutations()
	plan, err := e.surf.Plan(ctx, e.def)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range plan.Items {
		if it.Kind != "tracker-stages" && it.Action != "noop" {
			t.Errorf("item %+v must be a noop (secret values come back masked)", it)
		}
	}
	e.apply()
	if e.fake.mutations() != before {
		t.Fatalf("a noop apply mutated Air: %d -> %d", before, e.fake.mutations())
	}
}

func TestAutomationOmitsRepositoryHost(t *testing.T) {
	// Air 400s an automation repository that carries host: it must name the env-config's repo only.
	e := newEnv(t)
	e.apply()
	repo := e.fake.auto("fx/dev@main")["repository"].(obj)
	if _, ok := repo["host"]; ok {
		t.Fatalf("automation repository carries host: %v", repo)
	}
}

func TestEnvConfigRepositoryChangeStillDrifts(t *testing.T) {
	e := newEnv(t)
	e.apply()

	env := e.def.Factory.Environments["main"]
	for i := range env.Repos {
		if env.Repos[i].Write {
			env.Repos[i].URL = "https://github.com/acme/app2.git"
		}
	}
	e.def.Factory.Environments["main"] = env
	plan, err := e.surf.Plan(context.Background(), e.def)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan, "environment")["fx/main"]; got != "update" {
		t.Fatalf("environment action = %q, want update after the repo moved", got)
	}

	before := e.fake.mutations()
	e.apply()
	if e.fake.mutations() == before {
		t.Fatal("apply did not update a moved env-config")
	}
	if got := e.fake.env("fx/main")["repositoryName"]; got != "app2" {
		t.Fatalf("repositoryName = %v, want app2", got)
	}
}

func TestPaginationSeesEveryItem(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.fake.pageSize = 2 // three automations must span two pages
	e.apply()
	if got := e.fake.autoNames(); !reflect.DeepEqual(got, wantAutomations) {
		t.Fatalf("automations after apply = %v", got)
	}
	plan, err := e.surf.Plan(ctx, e.def)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range plan.Items {
		if it.Kind != "tracker-stages" && it.Action != "noop" {
			t.Errorf("paged plan item %+v must be a noop", it)
		}
	}
	before := e.fake.mutations()
	e.apply()
	if got := e.fake.mutations(); got != before {
		t.Fatalf("paged apply created duplicates: %d -> %d mutations", before, got)
	}
	if st, _ := e.surf.Status(ctx, e.def); !st.Deployed || st.Detail != "0/3 automations running, 1 environments" {
		t.Fatalf("status after apply = %+v", st)
	}
	if err := e.surf.Start(ctx, e.def, core.StartOpts{}); err != nil {
		t.Fatal(err)
	}
	for _, n := range wantAutomations {
		if e.fake.auto(n)["paused"] != false {
			t.Errorf("%s still paused", n)
		}
	}
	if st, _ := e.surf.Status(ctx, e.def); !st.Running || st.Detail != "3/3 automations running, 1 environments" {
		t.Fatalf("status running = %+v", st)
	}
	if err := e.surf.Stop(ctx, e.def, true); err != nil {
		t.Fatal(err)
	}
	for _, n := range wantAutomations {
		if e.fake.auto(n)["paused"] != true {
			t.Errorf("%s not paused", n)
		}
	}
	if err := e.surf.Remove(ctx, e.def, true); err != nil {
		t.Fatal(err)
	}
	if got := e.fake.autoNames(); len(got) != 0 {
		t.Fatalf("remove left automations %v", got)
	}
	if e.fake.env("fx/main") != nil {
		t.Fatal("remove left the env-config")
	}
}

func TestAfterChainingResolvesRealUpstreamID(t *testing.T) {
	e := newEnv(t)
	// "announce" sorts before its upstream "dev": the surface must still create dev first.
	e.def.Workflow.Nodes["announce"] = core.NodeSpec{Agent: "reviewer", After: []string{"dev"}, Config: map[string]any{"output": "read-only"}}
	plan, err := e.surf.Plan(context.Background(), e.def)
	if err != nil {
		t.Fatal(err)
	}
	if actions(plan, "automation")["fx/announce@main"] != "create" {
		t.Fatalf("plan = %v", actions(plan, "automation"))
	}
	e.apply()
	dev := e.fake.auto("fx/dev@main")
	ann := e.fake.auto("fx/announce@main")
	want := []any{obj{"triggerType": "EVENT", "source": "automation", "eventType": "automation.finished", "filters": obj{"automation_id": dev["automationId"]}}}
	if got := strip(ann["triggers"], "id"); !reflect.DeepEqual(got, want) {
		t.Fatalf("announce triggers = %v, want %v", got, want)
	}
	if n := e.fake.posts["fx/announce@main"]; n != 1 {
		t.Fatalf("announce saved %d times, want one snapshot", n)
	}

	// A chain cycle resolves in the second pass.
	e.def.Workflow.Nodes["review"] = core.NodeSpec{Agent: "reviewer", After: []string{"announce"}, On: []string{vcs.EventPRPush}, Config: map[string]any{"output": "read-only"}}
	e.def.Workflow.Nodes["announce"] = core.NodeSpec{Agent: "reviewer", After: []string{"dev", "review"}, Config: map[string]any{"output": "read-only"}}
	e.apply()
	ann, rev := e.fake.auto("fx/announce@main"), e.fake.auto("fx/review@main")
	if got := len(ann["triggers"].([]any)); got != 2 {
		t.Fatalf("announce triggers = %v", ann["triggers"])
	}
	last := rev["triggers"].([]any)[1].(obj)
	if last["filters"].(obj)["automation_id"] != ann["automationId"] {
		t.Fatalf("review chain = %v", last)
	}
}

func TestStartStopSendPaused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.surf.Start(ctx, e.def, core.StartOpts{}); err == nil {
		t.Fatal("Start before deploy must fail")
	}
	if st, _ := e.surf.Status(ctx, e.def); st.Deployed || st.Running {
		t.Fatalf("status before deploy = %+v", st)
	}
	e.apply()
	if st, _ := e.surf.Status(ctx, e.def); !st.Deployed || st.Running || st.Detail != "0/3 automations running, 1 environments" {
		t.Fatalf("status after apply = %+v", st)
	}
	if err := e.surf.Start(ctx, e.def, core.StartOpts{Foreground: true}); err != nil {
		t.Fatal(err)
	}
	for _, n := range wantAutomations {
		if e.fake.auto(n)["paused"] != false {
			t.Errorf("%s still paused", n)
		}
	}
	if st, _ := e.surf.Status(ctx, e.def); !st.Running || st.Detail != "3/3 automations running, 1 environments" {
		t.Fatalf("status running = %+v", st)
	}
	patches := e.fake.count("PATCH " + autoBase)
	if err := e.surf.Start(ctx, e.def, core.StartOpts{}); err != nil || e.fake.count("PATCH "+autoBase) != patches {
		t.Fatalf("Start must be idempotent (err %v)", err)
	}
	if err := e.surf.Stop(ctx, e.def, true); err != nil {
		t.Fatal(err)
	}
	for _, n := range wantAutomations {
		if e.fake.auto(n)["paused"] != true {
			t.Errorf("%s not paused", n)
		}
	}
}

func TestSlackNotificationPerSnapshot(t *testing.T) {
	// Channel name and type are arbitrary: Air reads only the channel's `air:` block.
	for name, ch := range map[string]map[string]any{
		"channel": {"air": map[string]any{"slack_channel_id": "C1"}},
		"user":    {"air": map[string]any{"slack_user_id": "U1"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			nc, err := notifications.Of(e.def.Factory)
			if err != nil {
				t.Fatal(err)
			}
			nc.Channels["alerts"] = ch
			e.def.Factory.Config[notifications.Section] = *nc
			e.apply()
			want := obj{"type": "SLACK", "config": obj{"channelId": "C1"}}
			if name == "user" {
				want = obj{"type": "SLACK", "config": obj{"userId": "U1"}}
			}
			for _, n := range wantAutomations {
				snap := e.fake.auto(n)["automationSnapshotId"].(string)
				if got := e.fake.notifications[snap]; !reflect.DeepEqual(got, want) {
					t.Errorf("%s notification = %v, want %v", n, got, want)
				}
			}
		})
	}
}

func TestChannelAirBindingValidation(t *testing.T) {
	cases := []struct {
		name     string
		channels map[string]map[string]any
		wantErr  string
	}{
		{
			name:     "legacy slack channel_id",
			channels: map[string]map[string]any{"slack": {"channel_id": "C1"}},
			wantErr:  "notifications.channels.slack.air.slack_channel_id",
		},
		{
			name:     "legacy slack user_id",
			channels: map[string]map[string]any{"slack": {"user_id": "U1"}},
			wantErr:  "notifications.channels.slack.air.slack_user_id",
		},
		{
			name:     "legacy typed slack channel_id",
			channels: map[string]map[string]any{"team": {"type": "slack", "channel_id": "C1"}},
			wantErr:  "notifications.channels.team.air.slack_channel_id",
		},
		{
			name:     "legacy air_outbound",
			channels: map[string]map[string]any{"relay": {"type": "webhook", "url": "https://hooks/c", "air_outbound": true}},
			wantErr:  "notifications.channels.relay.air.outbound_webhook",
		},
		{
			name:     "outbound_webhook without url",
			channels: map[string]map[string]any{"relay": {"air": map[string]any{"outbound_webhook": true}}},
			wantErr:  "notifications.channels.relay.url",
		},
		{
			name:     "scalar air block",
			channels: map[string]map[string]any{"alerts": {"air": "C1"}},
			wantErr:  "notifications.channels.alerts.air",
		},
		{
			name:     "unknown key in air block",
			channels: map[string]map[string]any{"alerts": {"air": map[string]any{"channel_id": "C1"}}},
			wantErr:  "notifications.channels.alerts.air",
		},
		{
			name: "multiple slack targets",
			channels: map[string]map[string]any{
				"a": {"air": map[string]any{"slack_channel_id": "C1"}},
				"b": {"air": map[string]any{"slack_user_id": "U1"}},
			},
			wantErr: `already set by channel "a"`,
		},
		{
			name:     "non-slack channel_id allowed",
			channels: map[string]map[string]any{"discord": {"type": "exec", "channel_id": "123"}},
			wantErr:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.def.Factory.Config[notifications.Section] = notifications.Config{Channels: tc.channels}
			cw, err := core.Compile(e.def, e.reg)
			if err != nil {
				t.Fatal(err)
			}
			errs := core.ValidateAgainstRegistry(cw, e.reg, "air")
			if tc.wantErr == "" {
				if len(errs) > 0 {
					t.Fatalf("unexpected errors: %v", errs)
				}
				return
			}
			if len(errs) == 0 || !strings.Contains(errs[0].Error(), tc.wantErr) {
				t.Fatalf("ValidateAgainstRegistry = %v, want substring %q", errs, tc.wantErr)
			}
			if _, err := e.surf.Plan(context.Background(), e.def); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Plan err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestHumanExecutorOnlyWhenEnabled(t *testing.T) {
	e := newEnv(t)
	e.apply()
	if e.fake.auto("fx/triage@main") != nil {
		t.Fatal("human nodes are skipped unless targets.air.human_automations is true")
	}
	e.def.Factory.Surfaces["air"].Config["human_automations"] = true
	e.apply()
	tri := e.fake.auto("fx/triage@main")
	if tri == nil || tri["executor"] != "HUMAN" || tri["agentAndModel"] != nil {
		t.Fatalf("triage = %v", tri)
	}
	if got := strip(tri["triggers"], "id"); !reflect.DeepEqual(got, []any{obj{"triggerType": "EVENT", "source": "github", "eventType": "issues.labeled", "filters": obj{"label": "needs-human"}}}) {
		t.Fatalf("triage triggers = %v", got)
	}
}

func TestSchedulesAndWebhookTriggers(t *testing.T) {
	e := newEnv(t)
	e.def.Factory.Config["webhooks"] = map[string]any{"deploy": map[string]any{}}
	e.def.Workflow.Nodes["review"] = core.NodeSpec{Agent: "reviewer", Config: map[string]any{"schedule": "interval: 30 */6 *", "webhook": "deploy", "output": "read-only"}}
	e.def.Workflow.Nodes["nightly"] = core.NodeSpec{Agent: "reviewer", Config: map[string]any{"schedule": "interval: 1 12 */100", "timezone": "Europe/Berlin", "output": "as-instructed"}}
	e.apply()
	if got := strip(e.fake.auto("fx/review@main")["triggers"], "id"); !reflect.DeepEqual(got, []any{
		obj{"triggerType": "SCHEDULED", "cronExpression": "interval: 30 */6 *", "timezone": "UTC"}, obj{"triggerType": "WEBHOOK"},
	}) {
		t.Errorf("review triggers = %v", got)
	}
	if got := strip(e.fake.auto("fx/nightly@main")["triggers"], "id"); !reflect.DeepEqual(got, []any{
		obj{"triggerType": "SCHEDULED", "cronExpression": "interval: 1 12 */100", "timezone": "Europe/Berlin"},
	}) {
		t.Errorf("nightly triggers = %v", got)
	}
	e.def.Workflow.Nodes["nightly"] = core.NodeSpec{Agent: "reviewer", Config: map[string]any{"schedule": "interval:30m"}}
	if _, err := e.surf.Plan(context.Background(), e.def); err == nil || !strings.Contains(err.Error(), "interval:30m") {
		t.Fatalf("err = %v", err)
	}
}

// hostMapper maps the few workflow events these tests use to native triggers of one host.
func hostMapper(req triggerkit.Request) ([]triggerkit.Native, bool) {
	f := triggerkit.Pick(req.Filters, "is_pr_draft", "label")
	switch req.Event {
	case core.EventStageChanged:
		if req.Via != triggerkit.ViaTracker {
			return nil, false
		}
		f["label"] = req.Tracker.LabelPrefix
		return triggerkit.One("github", "issues.labeled", f), true
	case trackerkit.EventLabelAdded:
		return triggerkit.One("github", "issues.labeled", f), true
	case vcs.EventPRPush:
		return triggerkit.One("github", "pull_request.synchronize", f), true
	}
	return nil, false
}

func TestCustomTriggerMapperIsUsed(t *testing.T) {
	e := newEnv(t)
	tc := e.def.Factory.Trackers["tasks"]
	tc.Adapter = "markdown"
	e.def.Factory.Trackers["tasks"] = tc
	triggerkit.Register(e.reg, core.DomainCore, "markdown", func(req triggerkit.Request) ([]triggerkit.Native, bool) {
		if req.Event != core.EventStageChanged {
			return nil, false
		}
		return triggerkit.One("custom", "moved."+req.Event, nil), true
	})
	e.apply()
	first := e.fake.auto("fx/dev@main")["triggers"].([]any)[0].(obj)
	if first["source"] != "custom" || first["eventType"] != "moved.stage.changed" {
		t.Fatalf("dev trigger = %v", first)
	}
	// pr.pushed is not the markdown mapper's: the environment's VCS maps it.
	if got := e.fake.auto("fx/review@main")["triggers"].([]any)[0].(obj)["eventType"]; got != "pull_request.synchronize" {
		t.Fatalf("review trigger = %v", got)
	}
}

// A pollable node kind with no Air trigger is unsupported, not bridged: the reconcile pass cannot start a node.
func TestUnmappedNodeEventFailsPlanBeforeAnyRequest(t *testing.T) {
	e := newEnv(t)
	e.def.Workflow.Nodes["review"] = core.NodeSpec{Agent: "reviewer", On: []string{trackerkit.EventTicketClosed}}
	_, err := e.surf.Plan(context.Background(), e.def)
	for _, want := range []string{`node "review"`, `"ticket.closed"`, "reconcile pass cannot start a node", "fix:", "heartbeat"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("plan error %v lacks %q", err, want)
		}
	}
	if n := e.requests(); n != 0 {
		t.Fatalf("Air got %d requests before validation failed", n)
	}
}

func TestUpdateDeleteAndForeignResourcesUntouched(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.fake.autos["foreign-1"] = obj{"automationId": "foreign-1", "name": "other/job", "paused": false}
	e.fake.envs["foreign-2"] = obj{"id": "foreign-2", "name": "someone/env"}
	e.apply()
	if err := e.surf.Start(ctx, e.def, core.StartOpts{}); err != nil {
		t.Fatal(err)
	}
	devID := e.fake.auto("fx/dev@main")["automationId"]

	rk := runtimekit.Config(e.def)
	rk.Models["fast"] = "model-fast-2"
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)
	delete(e.def.Workflow.Nodes, "review")
	env := e.def.Factory.Environments["main"]
	env.Network.Mode = "open"
	e.def.Factory.Environments["main"] = env
	plan, err := e.surf.Plan(ctx, e.def)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(plan, "automation"); !reflect.DeepEqual(got, map[string]string{
		"fx/dev@main": "update", "fx/reconcile": "update", "fx/review@main": "delete",
	}) {
		t.Fatalf("automations = %v", got)
	}
	for _, it := range plan.Items {
		if it.Name == "fx/dev@main" && it.Detail != "changed: agentAndModel" {
			t.Errorf("detail = %q", it.Detail)
		}
		if it.Name == "fx/main" && (it.Action != "update" || it.Detail != "changed: networkAccess") {
			t.Errorf("env item = %+v", it)
		}
	}
	e.apply()
	if got := e.fake.autoNames(); !reflect.DeepEqual(got, []string{"fx/dev@main", "fx/reconcile", "other/job"}) {
		t.Fatalf("automations = %v", got)
	}
	dev := e.fake.auto("fx/dev@main")
	if dev["automationId"] != devID || dev["agentAndModel"].(obj)["id"] != "model-fast-2" || dev["paused"] != false {
		t.Fatalf("dev must be updated in place and stay running: %v", dev)
	}
	if e.fake.env("fx/main")["networkAccess"] != "UNRESTRICTED" {
		t.Fatal("env-config not patched")
	}
	if e.fake.auto("other/job") == nil || e.fake.env("someone/env") == nil {
		t.Fatal("foreign resources must be left alone")
	}
}

func TestRemoveDeletesOnlyOwnResources(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.fake.autos["foreign-1"] = obj{"automationId": "foreign-1", "name": "other/job", "paused": true}
	e.apply()
	if err := e.surf.Remove(ctx, e.def, true); err != nil {
		t.Fatal(err)
	}
	if got := e.fake.autoNames(); !reflect.DeepEqual(got, []string{"other/job"}) {
		t.Fatalf("automations = %v", got)
	}
	if e.fake.env("fx/main") != nil {
		t.Fatal("env-config left behind")
	}
}

func TestBotsReconcile(t *testing.T) {
	e := newEnv(t)
	e.def.Factory.Surfaces["air"].Config["bots"] = map[string]any{"helper": map[string]any{"prompt": "help"}}
	e.apply()
	bot := func() obj {
		for _, b := range e.fake.bots {
			return b
		}
		return nil
	}
	if b := bot(); b == nil || b["name"] != "fx/helper" || b["projectId"] != "p1" || b["prompt"] != "help" {
		t.Fatalf("bot = %v", b)
	}
	e.def.Factory.Surfaces["air"].Config["bots"] = map[string]any{"helper": map[string]any{"prompt": "help more"}}
	e.apply()
	if b := bot(); b["prompt"] != "help more" || e.fake.count("PUT "+autoBase+"/bots/") != 1 {
		t.Fatalf("bot = %v", b)
	}
	e.def.Factory.Surfaces["air"].Config["bots"] = map[string]any{}
	e.apply()
	if len(e.fake.bots) != 0 {
		t.Fatalf("bots = %v", e.fake.bots)
	}
}

func TestPerServiceTokens(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.fake.tokens = map[string]string{envBase: "tb", autoBase: "ta", gwBase: "tg"}
	t.Setenv("AIR_API_TOKEN", "unified")
	t.Setenv("AIR_BACKEND_TOKEN", "tb")
	t.Setenv("AIR_AUTOMATIONS_TOKEN", "ta")
	t.Setenv("AIR_GATEWAY_TOKEN", "tg")
	e.apply()

	t.Setenv("AIR_GATEWAY_INVOKE", "1")
	if _, err := e.surf.RunTask(ctx, e.def, e.writeTask("T-1", "todo"), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if len(e.fake.runs) != 1 {
		t.Fatalf("gateway runs = %v", e.fake.runs)
	}

	// extra.*_token_env names other variables.
	t.Setenv("AIR_BACKEND_TOKEN", "")
	t.Setenv("MY_BACKEND", "tb")
	cfg := e.def.Factory.Surfaces["air"]
	cfg.Config = maps.Clone(cfg.Config)
	cfg.Config["extra"] = map[string]any{"base_url": e.srv.URL, "backend_token_env": "MY_BACKEND"}
	s, _ := air.New("air", cfg, e.reg)
	if _, err := s.Plan(ctx, e.def); err != nil {
		t.Fatal(err)
	}
	// Without its own token a service falls back to the unified one, which this stack rejects.
	t.Setenv("AIR_AUTOMATIONS_TOKEN", "")
	if _, err := s.Plan(ctx, e.def); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
}

func TestTokenEnvBeatsTokenCommand(t *testing.T) {
	e := newEnv(t)
	marker := bridgeStub(t)
	if _, err := surfaceWithExtra(t, e, nil).Plan(context.Background(), e.def); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("token command ran although the unified token is set")
	}
}

func TestTokenCommandResolvesPerAudience(t *testing.T) {
	e := newEnv(t)
	t.Setenv("AIR_API_TOKEN", "")
	marker := bridgeStub(t)
	e.fake.tokens = map[string]string{envBase: "tok-air-backend", autoBase: "tok-air-automations-backend", gwBase: "tok-air-automations-gateway"}
	ctx := context.Background()
	s := surfaceWithExtra(t, e, nil)
	if err := s.Apply(ctx, e.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIR_GATEWAY_INVOKE", "1")
	if _, err := s.RunTask(ctx, e.def, e.writeTask("T-1", "todo"), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	for _, aud := range []string{"air-backend", "air-automations-backend", "air-automations-gateway"} {
		if callsFor(t, marker, aud) == 0 {
			t.Fatalf("token command not run for audience %s", aud)
		}
	}
}

func TestTokenCommandCachedUntilTTL(t *testing.T) {
	e := newEnv(t)
	t.Setenv("AIR_API_TOKEN", "")
	marker := bridgeStub(t)
	e.fake.tokens = map[string]string{envBase: "tok-air-backend", autoBase: "tok-air-automations-backend", gwBase: "tok-air-automations-gateway"}
	ctx := context.Background()
	s := surfaceWithExtra(t, e, map[string]any{"token_ttl": "1h"})
	if _, err := s.Plan(ctx, e.def); err != nil {
		t.Fatal(err)
	}
	first := callsFor(t, marker, "air-backend")
	if first == 0 {
		t.Fatal("token command did not run")
	}
	if _, err := s.Plan(ctx, e.def); err != nil {
		t.Fatal(err)
	}
	if n := callsFor(t, marker, "air-backend"); n != first {
		t.Fatalf("calls inside the ttl = %d, want %d", n, first)
	}

	short := surfaceWithExtra(t, e, map[string]any{"token_ttl": "1ms"})
	if _, err := short.Plan(ctx, e.def); err != nil {
		t.Fatal(err)
	}
	before := callsFor(t, marker, "air-backend")
	time.Sleep(5 * time.Millisecond)
	if _, err := short.Plan(ctx, e.def); err != nil {
		t.Fatal(err)
	}
	if n := callsFor(t, marker, "air-backend"); n <= before {
		t.Fatalf("calls after the ttl = %d, want more than %d", n, before)
	}

	zero := surfaceWithExtra(t, e, map[string]any{"token_ttl": 0})
	if _, err := zero.Plan(ctx, e.def); err != nil {
		t.Fatalf("token_ttl 0: %v", err)
	}
	first = callsFor(t, marker, "air-backend")
	if _, err := zero.Plan(ctx, e.def); err != nil {
		t.Fatalf("token_ttl 0: %v", err)
	}
	if n := callsFor(t, marker, "air-backend"); n <= first {
		t.Fatalf("token_ttl 0 calls = %d, want more than %d", n, first)
	}
}

func TestTokenCommandFailureSendsNoRequest(t *testing.T) {
	e := newEnv(t)
	t.Setenv("AIR_API_TOKEN", "")
	dir := t.TempDir()
	bridge := filepath.Join(dir, "jcp-mcp-bridge")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, script := range []string{"#!/bin/sh\nexit 1\n", "#!/bin/sh\nexit 0\n"} {
		if err := os.WriteFile(bridge, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := surfaceWithExtra(t, e, nil).Plan(context.Background(), e.def)
		if err == nil || !strings.Contains(err.Error(), "air-backend") || !strings.Contains(err.Error(), "AIR_BACKEND_TOKEN or AIR_API_TOKEN") {
			t.Fatalf("script %q: err = %v", script, err)
		}
	}
	if len(e.fake.requests) != 0 {
		t.Fatal("no request may be sent without a token")
	}
	hint := "#!/bin/sh\necho 'Not logged in, run `jcp-mcp-bridge login` again' >&2\nexit 1\n"
	if err := os.WriteFile(bridge, []byte(hint), 0o755); err != nil {
		t.Fatal(err)
	}
	_, hintErr := surfaceWithExtra(t, e, nil).Plan(context.Background(), e.def)
	if hintErr == nil || !strings.Contains(hintErr.Error(), "jcp-mcp-bridge login") {
		t.Fatalf("command stderr dropped: err = %v", hintErr)
	}
	_, err := surfaceWithExtra(t, e, map[string]any{"token_cmd": "none"}).Plan(context.Background(), e.def)
	if err == nil || !strings.Contains(err.Error(), "AIR_BACKEND_TOKEN or AIR_API_TOKEN") {
		t.Fatalf("token_cmd none: err = %v", err)
	}
}

// bridgeStub puts a stub jcp-mcp-bridge on PATH that prints tok-<audience> and records its args.
func bridgeStub(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$@\" >> " + marker + "\nfor aud; do :; done\nprintf 'tok-%s\\n' \"$aud\"\n"
	if err := os.WriteFile(filepath.Join(dir, "jcp-mcp-bridge"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return marker
}

// surfaceWithExtra rebuilds the environment's Air surface with the given extra keys.
func surfaceWithExtra(t *testing.T, e *env, extra map[string]any) *air.Surface {
	t.Helper()
	s, err := airSurface(e, extra)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func airSurface(e *env, extra map[string]any) (*air.Surface, error) {
	cfg := e.def.Factory.Surfaces["air"]
	cfg.Config = maps.Clone(cfg.Config)
	m := map[string]any{"base_url": e.srv.URL}
	for k, v := range extra {
		m[k] = v
	}
	cfg.Config["extra"] = m
	return air.New("air", cfg, e.reg)
}

// callsFor counts the token command calls made for one audience.
func callsFor(t *testing.T, marker, audience string) int {
	t.Helper()
	b, err := os.ReadFile(marker)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if f := strings.Fields(line); len(f) > 0 && f[len(f)-1] == audience {
			n++
		}
	}
	return n
}

func TestTokenTTLIsValidated(t *testing.T) {
	e := newEnv(t)
	if _, err := airSurface(e, map[string]any{"token_ttl": "10"}); err == nil || !strings.Contains(err.Error(), "extra.token_ttl") {
		t.Fatalf("err = %v", err)
	}
	if _, err := airSurface(e, map[string]any{"token_ttl": 0}); err != nil {
		t.Fatalf("token_ttl 0: %v", err)
	}
}

func TestAuthAndConfigErrors(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	t.Setenv("AIR_API_TOKEN", "")
	if _, err := e.surf.Plan(ctx, e.def); err == nil || !strings.Contains(err.Error(), "AIR_BACKEND_TOKEN or AIR_API_TOKEN") {
		t.Fatalf("err = %v", err)
	}
	if len(e.fake.requests) != 0 {
		t.Fatal("no request may be sent without a token")
	}
	t.Setenv("AIR_API_TOKEN", "wrong")
	if _, err := e.surf.Plan(ctx, e.def); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
	t.Setenv("AIR_API_TOKEN", "tok")
	e.fake.failOn = "GET " + autoBase + "/automations/project/p1"
	if _, err := e.surf.Plan(ctx, e.def); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v", err)
	}
	e.fake.failOn = "POST " + envBase + "/env-configs"
	if err := e.surf.Apply(ctx, e.def, core.Plan{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if len(e.fake.autoNames()) != 0 {
		t.Fatal("automations must not be created after the env-config failed")
	}
}

func TestBaseURLFromEnv(t *testing.T) {
	e := newEnv(t)
	cfg := e.def.Factory.Surfaces["air"]
	cfg.Config = maps.Clone(cfg.Config)
	delete(cfg.Config, "extra")
	t.Setenv("AIR_API_URL", e.srv.URL+"/")
	s, _ := air.New("air", cfg, e.reg)
	if _, err := s.Plan(context.Background(), e.def); err != nil {
		t.Fatal(err)
	}
}

func TestPlanRejectsInvalidDefinition(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	for name, mutate := range map[string]func(d *core.Definition){
		"unknown tracker": func(d *core.Definition) {
			d.Factory.Environments = map[string]core.EnvironmentSpec{"main": {Tracker: "nope"}}
		},
		"unknown Air field": func(d *core.Definition) {
			d.Factory.Surfaces = map[string]core.SurfaceConfig{"air": {Type: "air", Config: map[string]any{"project_id": "p1", "environments": map[string]any{"main": map[string]any{"portz": 1}}}}}
		},
		"has no Air equivalent": func(d *core.Definition) {
			env := d.Factory.Environments["main"]
			env.Network.Mode = "sometimes"
			d.Factory.Environments = map[string]core.EnvironmentSpec{"main": env}
		},
		"at least one repo": func(d *core.Definition) {
			env := d.Factory.Environments["main"]
			env.Repos = nil
			d.Factory.Environments = map[string]core.EnvironmentSpec{"main": env}
		},
	} {
		bad := e.def
		bad.Factory.Surfaces = core.CloneMap(e.def.Factory.Surfaces)
		mutate(&bad)
		surf, err := air.New("air", bad.Factory.Surfaces["air"], e.reg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := surf.Plan(ctx, bad); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestRunTaskDryRunGateAndTick(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tr, err := e.reg.NewTracker("tasks", e.def.Factory.Trackers["tasks"])
	if err != nil {
		t.Fatal(err)
	}
	ref := e.writeTask("T-1", "todo")
	labels := func() []string {
		tf, err := tr.ReadTask(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		return trackerkit.Labels(tf)
	}
	for name, opts := range map[string]core.RunOpts{"dry-run": {DryRun: true}, "gate": {Step: true}} {
		res, err := e.surf.RunTask(ctx, e.def, ref, opts)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !res.DryRun || res.Applied != 0 || len(res.Effects) != 2 {
			t.Fatalf("%s: res = %+v", name, res)
		}
		if len(labels()) != 0 {
			t.Fatalf("%s mutated the task", name)
		}
	}
	res, err := e.surf.RunTask(ctx, e.def, ref, core.RunOpts{Environment: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if res.DryRun || res.Applied != 2 || !reflect.DeepEqual(labels(), []string{"seen"}) {
		t.Fatalf("tick res = %+v, labels %v", res, labels())
	}
	if len(e.fake.requests) != 0 {
		t.Fatal("an in-session RunTask must not call Air")
	}
	t.Setenv("AIR_EVENT_KIND", vcs.EventPRMerged)
	if res, err := e.surf.RunTask(ctx, e.def, ref, core.RunOpts{}); err != nil || len(res.Effects) != 0 {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if _, err := e.surf.RunTask(ctx, e.def, ref, core.RunOpts{Environment: "nope"}); err == nil {
		t.Fatal("want error for unknown environment")
	}
	if _, err := e.surf.RunTask(ctx, e.def, core.TaskRef{Tracker: "tasks", ID: "missing"}, core.RunOpts{}); err == nil {
		t.Fatal("want error for unknown task")
	}
}

func TestRunTaskCancelStopsAirRun(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.def.Workflow.Rules = append(e.def.Workflow.Rules, core.RawRule{ID: "cancel", On: []string{core.EventStageChanged},
		When: "task.stage == 'todo'", Do: []map[string]any{{"run.cancel": map[string]any{"run_id": "run-7"}}}})
	ref := e.writeTask("T-1", "todo")
	if _, err := e.surf.RunTask(ctx, e.def, ref, core.RunOpts{DryRun: true}); err != nil || len(e.fake.stopped) != 0 {
		t.Fatalf("a dry run must not stop anything (err %v, stopped %v)", err, e.fake.stopped)
	}
	if _, err := e.surf.RunTask(ctx, e.def, ref, core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(e.fake.stopped, []string{"run-7"}) {
		t.Fatalf("stopped = %v", e.fake.stopped)
	}
}

func TestRunTaskGatewayInvoke(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.apply()
	ref := e.writeTask("T-1", "todo")

	t.Setenv("AIR_SESSION", "1")
	t.Setenv("AIR_GATEWAY_INVOKE", "1")
	if _, err := e.surf.RunTask(ctx, e.def, ref, core.RunOpts{}); err != nil || len(e.fake.runs) != 0 {
		t.Fatalf("inside a session the session is the run (err %v, runs %v)", err, e.fake.runs)
	}
	t.Setenv("AIR_SESSION", "")
	ref = e.writeTask("T-2", "todo")
	if _, err := e.surf.RunTask(ctx, e.def, ref, core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	want := []obj{{"automationId": e.fake.auto("fx/dev@main")["automationId"], "outputBehaviour": "push-to-new-branch",
		"sourceBranch": "main", "taskId": "T-2", "tracker": "tasks"}}
	if !reflect.DeepEqual(e.fake.runs, want) {
		t.Fatalf("runs = %v, want %v", e.fake.runs, want)
	}
}

func TestAirSurfaceIsRegistered(t *testing.T) {
	e := newEnv(t)
	s, err := e.reg.NewSurface("air", e.def.Factory.Surfaces["air"])
	if err != nil || s.Name() != "air" {
		t.Fatalf("NewSurface: %v", err)
	}
}

func TestApplyIncludesAskCommandForAskEnabledRoleOnly(t *testing.T) {
	e := newEnv(t)
	rk := runtimekit.Config(e.def)
	role := rk.Roles["dev"]
	role.Settings = map[string]any{
		"ask": map[string]any{
			"enabled":          true,
			"channels":         []any{"tracker"},
			"wait_timeout":     "30m",
			"fallback_outcome": "blocked",
		},
	}
	rk.Roles["dev"] = role
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)

	plan, err := e.surf.Plan(context.Background(), e.def)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.surf.Apply(context.Background(), e.def, plan); err != nil {
		t.Fatal(err)
	}
	devPrompt, _ := e.fake.auto("fx/dev@main")["prompt"].(string)
	if !strings.Contains(devPrompt, `factory ask tracker "<question>" --wait 30m`) {
		t.Fatalf("dev automation prompt missing role-driven ask command:\n%s", devPrompt)
	}
	reviewAuto := e.fake.auto("fx/review@main")
	if reviewAuto != nil {
		if rp, _ := reviewAuto["prompt"].(string); strings.Contains(rp, " ask ") {
			t.Fatalf("review automation prompt should not include ask command:\n%s", rp)
		}
	}
}

func TestDesiredRejectsLocalOnlyHarnesses(t *testing.T) {
	for _, h := range []string{"shell", "command"} {
		e := newEnv(t)
		rk := runtimekit.Config(e.def)
		a := rk.Agents["dev"]
		a.Harness = h
		rk.Agents["dev"] = a
		e.def.Factory = runtimekit.Set(e.def.Factory, rk)
		if _, err := e.surf.Plan(context.Background(), e.def); err == nil || !strings.Contains(err.Error(), h) {
			t.Fatalf("harness %q: expected Plan error naming harness, got %v", h, err)
		}
	}
}

func TestAirAllowsReadOnlyAdditionalReposAndRejectsTwoWritable(t *testing.T) {
	// Read-only extra repos attach to the automation's additionalRepositories (not the env-config).
	e := newEnv(t)
	env := e.def.Factory.Environments["main"]
	env.Repos = []core.RepoSpec{
		{Name: "app", URL: "https://github.com/acme/app.git", Branch: "main", Write: true},
		{Name: "lib", URL: "https://github.com/acme/lib.git", Branch: "master"},
	}
	e.def.Factory.Environments["main"] = env
	e.apply()
	extra, _ := e.fake.auto("fx/dev@main")["additionalRepositories"].([]any)
	if len(extra) != 1 || extra[0].(obj)["repository"].(obj)["fullName"] != "acme/lib" || extra[0].(obj)["branch"] != "master" {
		t.Fatalf("dev@main additionalRepositories = %v, want [acme/lib@master]", extra)
	}
	if _, leaked := e.fake.env("fx/main")["additionalRepositories"]; leaked {
		t.Fatalf("env-config should not send additionalRepositories: %v", e.fake.env("fx/main"))
	}

	// Two writable repos still fail validate and Plan on Air, while local allows them.
	e2 := newEnv(t)
	env2 := e2.def.Factory.Environments["main"]
	env2.Repos = []core.RepoSpec{
		{Name: "app", URL: "https://github.com/acme/app.git", Branch: "main", Write: true},
		{Name: "lib", URL: "https://github.com/acme/lib.git", Branch: "main", Write: true},
	}
	e2.def.Factory.Environments["main"] = env2
	cw, err := core.Compile(e2.def, e2.reg)
	if err != nil {
		t.Fatalf("Compile should allow several writable repos: %v", err)
	}
	errs := core.ValidateAgainstRegistry(cw, e2.reg, "air")
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "at most 1 writable repo") {
		t.Fatalf("ValidateAgainstRegistry(air) = %v, want writable repo error", errs)
	}
	if _, err := e2.surf.Plan(context.Background(), e2.def); err == nil || !strings.Contains(err.Error(), "at most 1 writable repo") {
		t.Fatalf("Plan err = %v, want writable repo error", err)
	}
	for _, verr := range core.ValidateAgainstRegistry(cw, e2.reg, "local") {
		if strings.Contains(verr.Error(), "at most 1 writable repo") {
			t.Fatalf("local surface should not hit the Air repo limit: %v", verr)
		}
	}
}

func TestAirUsesDefaultGitIdentityUnlessExplicitlyOverridden(t *testing.T) {
	// Even when defaults.git is configured (e.g. for local sandboxes), Air keeps its own GitHub
	// authored identity by default and exports no GIT_AUTHOR_* / GIT_COMMITTER_* variables.
	e0 := newEnv(t)
	rk0 := runtimekit.Config(e0.def)
	rk0.Defaults.Git = runtimekit.GitIdentity{Name: "Factory Bot", Email: "bot@example.com"}
	e0.def.Factory = runtimekit.Set(e0.def.Factory, rk0)
	e0.apply()
	for _, raw := range e0.fake.env("fx/main")["variables"].([]any) {
		k := raw.(obj)["key"].(string)
		if strings.HasPrefix(k, "GIT_AUTHOR_") || strings.HasPrefix(k, "GIT_COMMITTER_") {
			t.Fatalf("unexpected git var %q exported by default on Air", k)
		}
	}

	// Explicit GIT_AUTHOR_* / GIT_COMMITTER_* env declarations still override on Air.
	e := newEnv(t)
	rk := runtimekit.Config(e.def)
	rk.Defaults.Env = map[string]runtimekit.EnvVarSpec{
		"GIT_AUTHOR_NAME":  {Value: "Custom Author"},
		"GIT_AUTHOR_EMAIL": {Value: "custom@example.com"},
	}
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)
	e.apply()
	vars := map[string]string{}
	for _, raw := range e.fake.env("fx/main")["variables"].([]any) {
		v := raw.(obj)
		vars[v["key"].(string)] = v["value"].(string)
	}
	if vars["GIT_AUTHOR_NAME"] != "Custom Author" || vars["GIT_AUTHOR_EMAIL"] != "custom@example.com" {
		t.Fatalf("explicit git overrides not exported: %v", vars)
	}
	if _, ok := vars["GIT_COMMITTER_NAME"]; ok {
		t.Fatalf("unexpected GIT_COMMITTER_NAME when not declared: %v", vars)
	}
}

// A definition repo that is the primary checkout keeps the plain, cwd-relative prompt.
func TestPrimaryDefinitionKeepsPlainPrompt(t *testing.T) {
	e := newEnv(t)
	e.def.Dir = filepath.Join(t.TempDir(), "app")
	writeRoles(t, e.def.Dir)
	e.apply()
	if prompt := e.fake.auto("fx/dev@main")["prompt"].(string); strings.Contains(prompt, "-C ") {
		t.Errorf("primary definition prompt must not pass -C:\n%s", prompt)
	}
}

// writeRoles writes the fixture's role files: dev at its declared path, reviewer at the default path.
func writeRoles(t *testing.T, dir string) {
	t.Helper()
	for rel, body := range map[string]string{
		"roles/dev/role.md":      "You are the developer.\n{{ include \"roles/_common.md\" }}",
		"roles/reviewer/role.md": "You are the reviewer.\n",
		"roles/_common.md":       "Shared rules.\n",
	} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// sectionPlugin claims the notifications section without the real channel validation.
type sectionPlugin struct{}

func (sectionPlugin) Name() string { return "notifications-section" }
func (sectionPlugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{Name: "notifications-section", Sections: []string{notifications.Section}})
	return nil
}

func TestSurfaceProvidedEnvIsNotUploaded(t *testing.T) {
	e := newEnv(t)
	t.Setenv("GH_TOKEN", "deployer-token")
	t.Setenv("OVERRIDE_TOKEN", "host-token")
	rk := runtimekit.Config(e.def)
	rk.Defaults.Env = map[string]runtimekit.EnvVarSpec{
		"GH_TOKEN":       {Required: true, Secret: true, ProvidedBy: "surface"},
		"OVERRIDE_TOKEN": {Required: true, Secret: true, ProvidedBy: "surface", Value: "explicit"},
	}
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)

	e.apply()
	vars := map[string]string{}
	for _, raw := range e.fake.env("fx/main")["variables"].([]any) {
		v := raw.(obj)
		vars[v["key"].(string)] = v["value"].(string)
	}
	if _, ok := vars["GH_TOKEN"]; ok {
		t.Errorf("surface-provided GH_TOKEN was uploaded: %v", vars)
	}
	if got := vars["OVERRIDE_TOKEN"]; got != "explicit" {
		t.Errorf("OVERRIDE_TOKEN = %q, want the explicit value to win", got)
	}
}

func (f *fakeAirBlocks) maskEnv(e obj) obj {
	masked := core.CloneMap(e)
	if f.realReadShape {
		if org, ok := masked["organization"].(string); ok {
			masked["organization"] = strings.ToLower(org)
		}
	}
	vars, ok := e["variables"].([]any)
	if !ok {
		return masked
	}
	mv, secrets := []any{}, []any{}
	for _, v := range vars {
		m := core.CloneMap(v.(obj))
		if m["isSecret"] == true {
			m["value"] = "***"
			if f.realReadShape {
				secrets = append(secrets, m)
				continue
			}
		} else if f.realReadShape {
			delete(m, "isSecret")
		}
		mv = append(mv, m)
	}
	masked["variables"] = mv
	if f.realReadShape {
		masked["secrets"] = secrets
	}
	return masked
}

func TestAirRealReadShapeAndTransientPause403(t *testing.T) {
	e := newEnv(t)
	e.fake.realReadShape = true
	e.fake.transientPause403 = 1
	t.Setenv("MY_SECRET", "s3cr3t")
	envSpec := e.def.Factory.Environments["main"]
	envSpec.Repos[0].URL = "https://github.com/AcmeOrg/app.git"
	e.def.Factory.Environments["main"] = envSpec
	rk := runtimekit.Config(e.def)
	rk.Defaults.Env = map[string]runtimekit.EnvVarSpec{
		"MY_SECRET": {Required: true, Secret: true, Description: "team secret"},
	}
	e.def.Factory = runtimekit.Set(e.def.Factory, rk)

	e.apply()

	// Re-planning against Air's real read shape (omitted list vars, split secrets, lowercased org,
	// trimmed prompt) must report noop for every environment and automation.
	plan, err := e.newSurface().Plan(context.Background(), e.def)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	for _, it := range plan.Items {
		if (it.Kind == "environment" || it.Kind == "automation") && it.Action != "noop" {
			t.Errorf("unexpected diff %s %s %s (%s)", it.Action, it.Kind, it.Name, it.Detail)
		}
	}

	// Changing a real env field while MY_SECRET is now unset in deployer env must PATCH without
	// repositoryUrl/orgProjectId AND must not overwrite the existing MY_SECRET in Air with "unset".
	t.Setenv("MY_SECRET", "")
	envSpec = e.def.Factory.Environments["main"]
	envSpec.Network.Mode = "open"
	e.def.Factory.Environments["main"] = envSpec
	e.apply()
	for _, raw := range e.fake.env("fx/main")["variables"].([]any) {
		v := raw.(obj)
		if v["key"] == "MY_SECRET" && v["value"] == "unset" {
			t.Fatalf("PATCH overwrote existing secret MY_SECRET with placeholder: %v", v)
		}
	}
}

func TestDedupeTriggersAndReconcileEnv(t *testing.T) {
	e := newEnv(t)
	// Node listens on both stage.changed (filtered issues.labeled) and label.added (unfiltered
	// issues.labeled); the unfiltered trigger subsumes the filtered one so Air does not double-fire.
	dev := e.def.Workflow.Nodes["dev"]
	dev.On = []string{core.EventStageChanged, trackerkit.EventLabelAdded}
	dev.Config = map[string]any{"output": "read-only"}
	e.def.Workflow.Nodes["dev"] = dev

	// Add an earlier-alphabetical env so default envs[0] would be "aaa", while def.Dir matches "team".
	e.def.Dir = filepath.Join(t.TempDir(), "team-def")
	writeRoles(t, e.def.Dir)
	e.def.Factory.Environments["aaa"] = core.EnvironmentSpec{
		Tracker: "tasks",
		Repos:   []core.RepoSpec{{Name: "other", URL: "https://github.com/acme/other.git", Write: true}},
	}
	e.def.Factory.Environments["team"] = core.EnvironmentSpec{
		Tracker: "tasks",
		Repos:   []core.RepoSpec{{Name: "team-def", URL: "https://github.com/acme/team-def.git", Write: true}},
	}

	e.apply()

	// dev@team should have exactly 1 issues.labeled trigger (unfiltered), not 2.
	trigs := e.fake.auto("fx/dev@team")["triggers"].([]any)
	if len(trigs) != 1 {
		t.Fatalf("dev@team triggers = %v, want 1 deduplicated trigger", trigs)
	}
	if _, hasFilters := trigs[0].(obj)["filters"]; hasFilters {
		t.Errorf("want unfiltered trigger to subsume filtered one, got %v", trigs[0])
	}

	// Auto-picked reconcile env must match def.Dir ("team"), not alphabetical "aaa".
	rec := e.fake.auto("fx/reconcile")
	if got := rec["environmentConfigId"]; got != e.fake.env("fx/team")["id"] {
		t.Errorf("auto reconcile env = %v, want fx/team (%v)", got, e.fake.env("fx/team")["id"])
	}
	// Project-repo automations automatically attach the definition repo and set FACTORY_DIR on the env-config.
	devOther := e.fake.auto("fx/dev@aaa")
	extra, _ := devOther["additionalRepositories"].([]any)
	if len(extra) != 1 || extra[0].(obj)["repository"].(obj)["fullName"] != "acme/team-def" {
		t.Errorf("dev@aaa additionalRepositories = %v, want [acme/team-def]", extra)
	}
	aaaVars := map[string]string{}
	for _, raw := range e.fake.env("fx/aaa")["variables"].([]any) {
		v := raw.(obj)
		aaaVars[v["key"].(string)] = v["value"].(string)
	}
	if aaaVars["FACTORY_DIR"] != "/workspaces/team-def" || aaaVars["FACTORY_SURFACE"] != "air" {
		t.Errorf("fx/aaa vars = %v, want FACTORY_DIR=/workspaces/team-def and FACTORY_SURFACE=air", aaaVars)
	}
	if p := devOther["prompt"].(string); !strings.Contains(p, "FACTORY_NODE=dev FACTORY_TASK=<id> factory begin") || !strings.Contains(p, `$FACTORY_DIR/.air/cloud/startup.sh`) || strings.Contains(p, "-C ") {
		t.Errorf("dev@aaa prompt should carry step-0 startup bootstrap without -C:\n%s", p)
	}
	// Definition-repo automation does not duplicate itself and sets no FACTORY_DIR.
	devTeam := e.fake.auto("fx/dev@team")
	if _, hasExtra := devTeam["additionalRepositories"]; hasExtra {
		t.Errorf("dev@team should not duplicate definition repo in additionalRepositories: %v", devTeam["additionalRepositories"])
	}
	if p := devTeam["prompt"].(string); strings.Contains(p, `startup.sh`) {
		t.Errorf("dev@team prompt should not carry step-0 startup bootstrap:\n%s", p)
	}
	for _, raw := range e.fake.env("fx/team")["variables"].([]any) {
		if raw.(obj)["key"] == "FACTORY_DIR" {
			t.Errorf("fx/team should not set FACTORY_DIR")
		}
	}

	// Explicit reconcile_env overrides auto-pick.
	e.def.Factory.Surfaces["air"].Config["reconcile_env"] = "main"
	e.apply()
	rec = e.fake.auto("fx/reconcile")
	if got := rec["environmentConfigId"]; got != e.fake.env("fx/main")["id"] {
		t.Errorf("explicit reconcile_env = %v, want fx/main (%v)", got, e.fake.env("fx/main")["id"])
	}

	// Unknown reconcile_env fails validation.
	e.def.Factory.Surfaces["air"].Config["reconcile_env"] = "no-such-env"
	cw, err := core.Compile(e.def, e.reg)
	if err != nil {
		t.Fatal(err)
	}
	errs := core.ValidateAgainstRegistry(cw, e.reg, "air")
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "reconcile_env") {
		t.Fatalf("expected reconcile_env validation error, got %v", errs)
	}
}

func TestDefaultTokenCmdUsesPilotBridgeConfigWhenPresent(t *testing.T) {
	e := newEnv(t)
	home := t.TempDir()
	pilotDir := filepath.Join(home, ".config", "jcp-mcp-bridge-pilot")
	if err := os.MkdirAll(pilotDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pilotDir, "tokens.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("JCP_MCP_CLIENT_ID", "")
	t.Setenv("JCP_MCP_CONFIG_DIR", "")
	t.Setenv("JCP_MCP_REDIRECT_PATH", "")
	t.Setenv("AIR_API_TOKEN", "")
	t.Setenv("AIR_BACKEND_TOKEN", "")
	t.Setenv("AIR_AUTOMATIONS_TOKEN", "")
	t.Setenv("AIR_GATEWAY_TOKEN", "")

	binDir := t.TempDir()
	marker := filepath.Join(binDir, "env.txt")
	script := "#!/bin/sh\nprintf '%s|%s|%s\\n' \"$JCP_MCP_CLIENT_ID\" \"$JCP_MCP_REDIRECT_PATH\" \"$JCP_MCP_CONFIG_DIR\" >> " + marker + "\nprintf 'tok\\n'\n"
	if err := os.WriteFile(filepath.Join(binDir, "jcp-mcp-bridge"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	s := surfaceWithExtra(t, e, map[string]any{})
	if _, err := s.Status(context.Background(), e.def); err != nil {
		t.Fatalf("Status: %v", err)
	}
	got, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	want := "pi-lot|/oauth2redirect|" + pilotDir
	if !strings.Contains(string(got), want) {
		t.Errorf("bridge env = %q, want line %q", string(got), want)
	}
}
