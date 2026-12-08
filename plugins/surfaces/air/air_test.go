package air_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/agents"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/journals/none"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/markdown"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/surfaces/air"
)

// fakeAir is an in-memory Air Cloud API.
type fakeAir struct {
	mu       sync.Mutex
	token    string
	items    map[string]map[string]map[string]any // kind -> id -> resource
	next     int
	requests []string
	failOn   string // "METHOD kind" that answers 500
}

func newFakeAir() *fakeAir {
	return &fakeAir{token: "tok", items: map[string]map[string]map[string]any{"environments": {}, "automations": {}}}
}

func (f *fakeAir) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		http.Error(w, "bad token", http.StatusUnauthorized)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "projects" || parts[1] != "p1" {
		http.NotFound(w, r)
		return
	}
	kind, id := parts[2], ""
	if len(parts) > 3 {
		id = parts[3]
	}
	store, ok := f.items[kind]
	if !ok {
		http.NotFound(w, r)
		return
	}
	f.requests = append(f.requests, r.Method+" "+kind)
	if f.failOn == r.Method+" "+kind {
		http.Error(w, "boom", http.StatusInternalServerError)
		return
	}
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.Method {
	case http.MethodGet:
		items := make([]map[string]any, 0, len(store))
		for _, v := range store {
			items = append(items, v)
		}
		sort.Slice(items, func(i, j int) bool { return items[i]["name"].(string) < items[j]["name"].(string) })
		reply(map[string]any{"items": items})
	case http.MethodPost:
		f.next++
		res := map[string]any{"id": fmt.Sprintf("%s-%d", kind, f.next), "name": body["name"], "spec": body["spec"], "enabled": body["enabled"] == true}
		store[res["id"].(string)] = res
		reply(res)
	case http.MethodPut:
		res, ok := store[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		res["name"], res["spec"] = body["name"], body["spec"]
		reply(res)
	case http.MethodPatch:
		res, ok := store[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		res["enabled"] = body["enabled"] == true
		reply(res)
	case http.MethodDelete:
		if _, ok := store[id]; !ok {
			http.NotFound(w, r)
			return
		}
		delete(store, id)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakeAir) names(kind string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, v := range f.items[kind] {
		out = append(out, v["name"].(string))
	}
	sort.Strings(out)
	return out
}

func (f *fakeAir) byName(kind, name string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range f.items[kind] {
		if v["name"] == name {
			return v
		}
	}
	return nil
}

func (f *fakeAir) put(kind, id, name string, enabled bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[kind][id] = map[string]any{"id": id, "name": name, "enabled": enabled, "spec": map[string]any{"foreign": true}}
}

func (f *fakeAir) count(req string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r == req {
			n++
		}
	}
	return n
}

func (f *fakeAir) mutations() int {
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

type env struct {
	t      *testing.T
	fake   *fakeAir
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
	t.Setenv("AIR_API_TOKEN", "tok")
	t.Setenv("AIR_API_URL", "")
	t.Setenv("AIR_EVENT_KIND", "")
	fake := newFakeAir()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	e := &env{t: t, fake: fake, srv: srv, stages: &[][]string{}, mu: &sync.Mutex{}, tasks: filepath.Join(t.TempDir(), "tasks")}

	defDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(defDir, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(defDir, "tools", "extra.sh"), []byte("echo extra-tool\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e.def = core.Definition{Dir: defDir,
		Factory: core.FactoryConfig{
			Name:     "fx",
			Defaults: core.DefaultsConfig{Harness: "shell", Tools: []string{"base"}},
			Models:   map[string]string{"fast": "model-fast-1"},
			Trackers: map[string]core.TrackerConfig{"tasks": {Adapter: "recorder", Path: e.tasks}},
			Tools: map[string]core.ToolSpec{
				"base": {UV: []string{"ruff"}, Script: "tools/extra.sh"},
				"go":   {Bin: []core.BinToolSpec{{Name: "gotool", URL: "https://x/go.tgz", Member: "bin/gotool", SHA256: map[string]string{"linux/amd64": "abc123"}}}},
			},
			MCPs: map[string]core.MCPSpec{
				"gh":    {Air: &core.AirMCPBinding{Connector: "github-conn"}, ReadOnly: true},
				"local": {Local: &core.LocalMCPBinding{Command: "x"}},
			},
			Roles: map[string]core.RoleSpec{
				"dev":      {Tools: []string{"go"}, MCPs: []string{"gh", "local"}},
				"reviewer": {},
			},
			Agents: map[string]core.AgentSpec{
				"dev":      {Role: "dev", Model: "fast", Harness: "shell", Reasoning: "high"},
				"reviewer": {Role: "reviewer", Harness: "shell"},
				"human":    {Harness: "human"},
			},
			Environments: map[string]core.EnvironmentSpec{
				"main": {Tracker: "tasks", Setup: "echo env-setup",
					Repos:   []core.RepoSpec{{Name: "app", URL: "https://git/app.git", Branch: "main", Write: true}, {Name: "docs", URL: "https://git/docs.git"}},
					Network: core.NetworkPolicy{Mode: "allowlist", Allow: []string{"proxy.golang.org", "github.com"}}},
			},
			Surfaces: map[string]core.SurfaceConfig{"air": {Type: "air", ProjectID: "p1", Extra: map[string]any{"base_url": srv.URL}}},
			Targets: map[string]map[string]any{"air": {
				"binary":         map[string]any{"url": "https://dl/factory", "sha256": "deadbeef"},
				"reconcile_cron": "*/5 * * * *",
			}},
		},
		Workflow: core.WorkflowConfig{
			Stages: core.StagesConfig{Final: []string{"done"}, Waiting: map[string]core.WaitingStageSpec{"in-review": {Wait: "false"}},
				Working: map[string]core.WorkingStageSpec{"todo": {Node: "dev", Timeout: "1h"}}},
			Rules: []core.RawRule{{ID: "tag", On: []string{core.EventStageChanged}, When: "task.stage == 'todo'",
				Do: []map[string]any{{"label.set": "seen"}}}},
			Nodes: map[string]core.NodeSpec{
				"dev":    {Agent: "dev", On: []string{core.EventStageChanged}, Schedule: "0 * * * *", When: "task.stage == 'todo'", Output: "create-pr"},
				"review": {Agent: "reviewer", On: []string{core.EventPRPush}, Output: "read-only"},
				"triage": {Agent: "human", On: []string{core.EventManual}},
			},
		},
	}
	e.reg = core.NewRegistry()
	for _, p := range []core.Plugin{markdown.Plugin(), agents.Plugin(), none.Plugin(), air.Plugin()} {
		if err := e.reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	e.reg.RegisterTracker("recorder", func(name string, cfg core.TrackerConfig) (core.Tracker, error) {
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

func actions(p core.Plan, kind string) map[string]string {
	out := map[string]string{}
	for _, it := range p.Items {
		if it.Kind == kind {
			out[it.Name] = it.Action
		}
	}
	return out
}

var wantAutomations = []string{
	"fx/dev/schedule@main", "fx/dev/stage.changed@main", "fx/reconcile", "fx/review/pr.pushed@main",
}

func TestPlanFromEmptyAir(t *testing.T) {
	e := newEnv(t)
	plan, err := e.surf.Plan(context.Background(), e.def)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Surface != "air" {
		t.Fatalf("surface = %q", plan.Surface)
	}
	if got := actions(plan, "environment"); !reflect.DeepEqual(got, map[string]string{"fx/main": "create"}) {
		t.Fatalf("environments = %v", got)
	}
	autos := actions(plan, "automation")
	if len(autos) != len(wantAutomations) {
		t.Fatalf("automations = %v", autos)
	}
	for _, n := range wantAutomations {
		if autos[n] != "create" {
			t.Errorf("%s = %q", n, autos[n])
		}
	}
	if _, human := autos["fx/triage/manual@main"]; human {
		t.Error("human nodes get no automation")
	}
	if got := actions(plan, "tracker-stages"); got["tasks"] != "update" {
		t.Fatalf("stages = %v", got)
	}
	if e.fake.mutations() != 0 {
		t.Fatal("Plan must not mutate Air")
	}
}

func TestApplyCreatesPausedAutomationsAndEnsuresStages(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	plan, _ := e.surf.Plan(ctx, e.def)
	if err := e.surf.Apply(ctx, e.def, plan); err != nil {
		t.Fatal(err)
	}
	if got := e.fake.names("environments"); !reflect.DeepEqual(got, []string{"fx/main"}) {
		t.Fatalf("environments = %v", got)
	}
	if got := e.fake.names("automations"); !reflect.DeepEqual(got, wantAutomations) {
		t.Fatalf("automations = %v", got)
	}
	for _, n := range wantAutomations {
		if e.fake.byName("automations", n)["enabled"] != false {
			t.Errorf("%s must be paused on create", n)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(*e.stages) != 1 || !reflect.DeepEqual((*e.stages)[0], []string{"done", "in-review", "todo"}) {
		t.Fatalf("EnsureStages calls = %v", *e.stages)
	}
}

func TestEnvironmentSpecContent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.surf.Apply(ctx, e.def, core.Plan{}); err != nil { // empty plan is recomputed
		t.Fatal(err)
	}
	spec := e.fake.byName("environments", "fx/main")["spec"].(map[string]any)
	repos := spec["repos"].([]any)
	if len(repos) != 2 || repos[0].(map[string]any)["write"] != true || repos[0].(map[string]any)["url"] != "https://git/app.git" {
		t.Fatalf("repos = %v", repos)
	}
	if got := spec["domains"]; !reflect.DeepEqual(got, []any{"github.com", "proxy.golang.org"}) {
		t.Fatalf("domains = %v", got)
	}
	conns := spec["mcp_connectors"].([]any)
	if len(conns) != 1 || conns[0].(map[string]any)["connector"] != "github-conn" || conns[0].(map[string]any)["name"] != "gh" {
		t.Fatalf("connectors = %v (only MCPs with an Air binding belong here)", conns)
	}
	script := spec["setup_script"].(string)
	for _, want := range []string{
		"set -euo pipefail",
		"curl -fsSL 'https://dl/factory' -o /usr/local/bin/factory",
		"'deadbeef  /usr/local/bin/factory' | sha256sum -c -",
		"uv tool install 'ruff'",
		"echo extra-tool",
		"'abc123  /tmp/gotool.dl' | sha256sum -c -",
		"tar -xzOf /tmp/gotool.dl 'bin/gotool' > /usr/local/bin/gotool",
		"echo env-setup",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("setup script lacks %q:\n%s", want, script)
		}
	}
	if strings.Index(script, "factory") > strings.Index(script, "uv tool") {
		t.Error("the pinned binary must be installed before the tools")
	}

	auto := e.fake.byName("automations", "fx/dev/stage.changed@main")["spec"].(map[string]any)
	if auto["environment"] != "fx/main" || auto["node"] != "dev" || auto["output"] != "create-pr" {
		t.Fatalf("automation = %v", auto)
	}
	if trig := auto["trigger"].(map[string]any); trig["type"] != "event" || trig["event"] != "stage.changed" || trig["filter"] != "task.stage == 'todo'" {
		t.Fatalf("trigger = %v", trig)
	}
	if agent := auto["agent"].(map[string]any); agent["model"] != "model-fast-1" || agent["reasoning"] != "high" || agent["role"] != "dev" {
		t.Fatalf("agent = %v", agent)
	}
	sched := e.fake.byName("automations", "fx/dev/schedule@main")["spec"].(map[string]any)["trigger"].(map[string]any)
	if sched["type"] != "schedule" || sched["cron"] != "0 * * * *" {
		t.Fatalf("schedule trigger = %v", sched)
	}
	rec := e.fake.byName("automations", "fx/reconcile")["spec"].(map[string]any)
	if rec["trigger"].(map[string]any)["cron"] != "*/5 * * * *" || rec["environment"] != "fx/main" {
		t.Fatalf("reconcile = %v", rec)
	}
}

func TestPlanAfterApplyIsNoopAndApplyIdempotent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.surf.Apply(ctx, e.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	before := e.fake.mutations()
	plan, err := e.surf.Plan(ctx, e.def)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range plan.Items {
		if it.Kind != "tracker-stages" && it.Action != "noop" {
			t.Errorf("item %+v must be a noop", it)
		}
	}
	if err := e.surf.Apply(ctx, e.def, plan); err != nil {
		t.Fatal(err)
	}
	if e.fake.mutations() != before {
		t.Fatalf("a noop apply mutated Air: %d -> %d", before, e.fake.mutations())
	}
}

func TestStartStopTogglesAutomations(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.surf.Start(ctx, e.def, core.StartOpts{}); err == nil {
		t.Fatal("Start before deploy must fail")
	}
	if st, _ := e.surf.Status(ctx, e.def); st.Deployed || st.Running {
		t.Fatalf("status before deploy = %+v", st)
	}
	if err := e.surf.Apply(ctx, e.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.surf.Status(ctx, e.def); !st.Deployed || st.Running || st.Detail != "0/4 automations enabled, 1 environments" {
		t.Fatalf("status after apply = %+v", st)
	}
	if err := e.surf.Start(ctx, e.def, core.StartOpts{Foreground: true}); err != nil {
		t.Fatal(err)
	}
	for _, n := range wantAutomations {
		if e.fake.byName("automations", n)["enabled"] != true {
			t.Errorf("%s not enabled", n)
		}
	}
	if st, _ := e.surf.Status(ctx, e.def); !st.Running || st.Detail != "4/4 automations enabled, 1 environments" {
		t.Fatalf("status running = %+v", st)
	}
	patches := e.fake.count("PATCH automations")
	if err := e.surf.Start(ctx, e.def, core.StartOpts{}); err != nil || e.fake.count("PATCH automations") != patches {
		t.Fatalf("Start must be idempotent (err %v)", err)
	}
	if err := e.surf.Stop(ctx, e.def, true); err != nil {
		t.Fatal(err)
	}
	for _, n := range wantAutomations {
		if e.fake.byName("automations", n)["enabled"] != false {
			t.Errorf("%s not paused", n)
		}
	}
	if st, _ := e.surf.Status(ctx, e.def); st.Running || !st.Deployed {
		t.Fatalf("status stopped = %+v", st)
	}
}

func TestUpdateAndDeleteAndForeignResourcesUntouched(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.fake.put("automations", "foreign-1", "other-factory/job", true)
	e.fake.put("environments", "foreign-2", "someone/env", false)
	if err := e.surf.Apply(ctx, e.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	if err := e.surf.Start(ctx, e.def, core.StartOpts{}); err != nil {
		t.Fatal(err)
	}

	// Change a model (spec of dev automations) and drop the review node.
	e.def.Factory.Models["fast"] = "model-fast-2"
	delete(e.def.Workflow.Nodes, "review")
	plan, err := e.surf.Plan(ctx, e.def)
	if err != nil {
		t.Fatal(err)
	}
	autos := actions(plan, "automation")
	want := map[string]string{
		"fx/dev/schedule@main": "update", "fx/dev/stage.changed@main": "update",
		"fx/reconcile": "noop", "fx/review/pr.pushed@main": "delete",
	}
	if !reflect.DeepEqual(autos, want) {
		t.Fatalf("automations = %v", autos)
	}
	for _, it := range plan.Items {
		if it.Name == "fx/dev/schedule@main" && it.Detail != "changed: agent" {
			t.Errorf("detail = %q", it.Detail)
		}
	}
	if err := e.surf.Apply(ctx, e.def, plan); err != nil {
		t.Fatal(err)
	}
	if got := e.fake.names("automations"); !reflect.DeepEqual(got, []string{"fx/dev/schedule@main", "fx/dev/stage.changed@main", "fx/reconcile", "other-factory/job"}) {
		t.Fatalf("automations = %v", got)
	}
	dev := e.fake.byName("automations", "fx/dev/stage.changed@main")
	if dev["spec"].(map[string]any)["agent"].(map[string]any)["model"] != "model-fast-2" {
		t.Fatalf("spec not updated: %v", dev["spec"])
	}
	if dev["enabled"] != true {
		t.Fatal("an update must keep the automation enabled")
	}
	if e.fake.byName("automations", "other-factory/job")["enabled"] != true || e.fake.byName("environments", "someone/env") == nil {
		t.Fatal("foreign resources must be left alone")
	}
}

func TestRemoveDeletesOnlyOwnResources(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.fake.put("automations", "foreign-1", "other/job", false)
	if err := e.surf.Apply(ctx, e.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	if err := e.surf.Remove(ctx, e.def, true); err != nil {
		t.Fatal(err)
	}
	if got := e.fake.names("automations"); !reflect.DeepEqual(got, []string{"other/job"}) {
		t.Fatalf("automations = %v", got)
	}
	if got := e.fake.names("environments"); len(got) != 0 {
		t.Fatalf("environments = %v", got)
	}
	if st, _ := e.surf.Status(ctx, e.def); st.Deployed {
		t.Fatalf("status = %+v", st)
	}
}

func TestAuthAndConfigErrors(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	t.Setenv("AIR_API_TOKEN", "")
	if _, err := e.surf.Plan(ctx, e.def); err == nil || !strings.Contains(err.Error(), "AIR_API_TOKEN") {
		t.Fatalf("err = %v", err)
	}
	if e.fake.mutations()+len(e.fake.requests) != 0 {
		t.Fatal("no request may be sent without a token")
	}

	t.Setenv("AIR_API_TOKEN", "wrong")
	if _, err := e.surf.Plan(ctx, e.def); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}

	t.Setenv("AIR_API_TOKEN", "tok")
	noProject := e.def
	cfg := noProject.Factory.Surfaces["air"]
	cfg.ProjectID = ""
	s, _ := air.New("air", cfg, e.reg)
	if _, err := s.Plan(ctx, e.def); err == nil || !strings.Contains(err.Error(), "project_id") {
		t.Fatalf("err = %v", err)
	}

	e.fake.failOn = "GET automations"
	if _, err := e.surf.Plan(ctx, e.def); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v", err)
	}
	e.fake.failOn = "POST environments"
	if err := e.surf.Apply(ctx, e.def, core.Plan{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if len(e.fake.names("automations")) != 0 {
		t.Fatal("automations must not be created after the environment failed")
	}
}

func TestTokenEnvAndBaseURLFromConfig(t *testing.T) {
	e := newEnv(t)
	t.Setenv("AIR_API_TOKEN", "")
	t.Setenv("MY_AIR_TOKEN", "tok")
	cfg := e.def.Factory.Surfaces["air"]
	cfg.Extra = map[string]any{"base_url": e.srv.URL + "/", "token_env": "MY_AIR_TOKEN"}
	s, err := air.New("air", cfg, e.reg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Plan(context.Background(), e.def); err != nil {
		t.Fatal(err)
	}
	// AIR_API_URL is the fallback when extra.base_url is absent.
	cfg.Extra = map[string]any{"token_env": "MY_AIR_TOKEN"}
	t.Setenv("AIR_API_URL", e.srv.URL)
	s, _ = air.New("air", cfg, e.reg)
	if _, err := s.Plan(context.Background(), e.def); err != nil {
		t.Fatal(err)
	}
}

func TestPlanRejectsInvalidDefinition(t *testing.T) {
	e := newEnv(t)
	bad := e.def
	bad.Factory.Environments = map[string]core.EnvironmentSpec{"main": {Tracker: "nope"}}
	if _, err := e.surf.Plan(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "unknown tracker") {
		t.Fatalf("err = %v", err)
	}
	bad = e.def
	bad.Factory.Targets = map[string]map[string]any{"air": {"binary": map[string]any{"url": "u"}}}
	if _, err := e.surf.Plan(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunTaskDryRunGateAndTick(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	tr, err := e.reg.NewTracker("tasks", e.def.Factory.Trackers["tasks"])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.tasks, "T-1.md"), []byte("---\nid: T-1\ntitle: Do it\nstage: todo\n---\n\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ref := core.TaskRef{Tracker: "tasks", ID: "T-1"}
	labels := func() []string {
		tf, err := tr.ReadTask(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		return tf.Labels
	}

	for name, opts := range map[string]core.RunOpts{"dry-run": {DryRun: true}, "gate": {Step: true}} {
		res, err := e.surf.RunTask(ctx, e.def, ref, opts)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !res.DryRun || res.Applied != 0 || len(res.Effects) != 2 {
			t.Fatalf("%s: res = %+v", name, res)
		}
		kinds := []string{res.Effects[0].Kind, res.Effects[1].Kind}
		sort.Strings(kinds)
		if !reflect.DeepEqual(kinds, []string{core.EffectLabelSet, core.EffectRunStart}) {
			t.Fatalf("%s: effects = %v", name, kinds)
		}
		if len(labels()) != 0 {
			t.Fatalf("%s mutated the task", name)
		}
	}

	res, err := e.surf.RunTask(ctx, e.def, ref, core.RunOpts{Environment: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if res.DryRun || res.Applied != 2 {
		t.Fatalf("tick res = %+v", res)
	}
	if got := labels(); !reflect.DeepEqual(got, []string{"seen"}) {
		t.Fatalf("labels = %v", got)
	}
	if e.fake.mutations() != 0 {
		t.Fatal("RunTask is in-session: it must not touch the Air API")
	}

	// An explicit event kind is honoured and may match nothing.
	t.Setenv("AIR_EVENT_KIND", core.EventPRMerged)
	res, err = e.surf.RunTask(ctx, e.def, ref, core.RunOpts{})
	if err != nil || len(res.Effects) != 0 {
		t.Fatalf("res = %+v, %v", res, err)
	}

	if _, err := e.surf.RunTask(ctx, e.def, ref, core.RunOpts{Environment: "nope"}); err == nil {
		t.Fatal("want error for unknown environment")
	}
	if _, err := e.surf.RunTask(ctx, e.def, core.TaskRef{Tracker: "tasks", ID: "missing"}, core.RunOpts{}); err == nil {
		t.Fatal("want error for unknown task")
	}
}

func TestSupportedEffectsAndPlugin(t *testing.T) {
	e := newEnv(t)
	if got := e.surf.SupportedEffects(); len(got) != 20 || e.surf.Name() != "air" {
		t.Fatalf("effects = %v", got)
	}
	if !e.reg.HasSurface("air") {
		t.Fatal("air surface not registered")
	}
	s, err := e.reg.NewSurface("air", e.def.Factory.Surfaces["air"])
	if err != nil || s.Name() != "air" {
		t.Fatalf("NewSurface: %v", err)
	}
}

func TestApplyResolvesConfiguredJournal(t *testing.T) {
	e := newEnv(t)
	cfg := e.def.Factory.Surfaces["air"]
	cfg.Journal = "missing"
	s, err := air.New("air", cfg, e.reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Apply(context.Background(), e.def, core.Plan{}); err == nil || !strings.Contains(err.Error(), `unknown journal "missing"`) {
		t.Fatalf("err = %v", err)
	}
	opened := ""
	e.reg.RegisterJournal("custom", func(name string, _ core.JournalConfig) (core.Journal, error) {
		opened = name
		return e.reg.NewJournal("none", core.JournalConfig{})
	})
	cfg.Journal = "custom"
	s, _ = air.New("air", cfg, e.reg)
	if err := s.Apply(context.Background(), e.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	if opened != "custom" {
		t.Fatalf("opened = %q", opened)
	}
}

func TestParallelNodesCompileToSeparateAutomationsWithSettings(t *testing.T) {
	e := newEnv(t)
	e.def.Factory.Agents["dev-alt"] = core.AgentSpec{
		Role: "dev", Model: "strong", Harness: "codex", Reasoning: "medium",
		Settings: map[string]any{"style": "minimal"},
	}
	e.def.Workflow.Nodes = map[string]core.NodeSpec{
		"impl-a": {
			Agent: "dev", On: []string{core.EventStageChanged}, When: `task.stage == "todo"`, Output: "push-to-source",
			Settings: map[string]any{"branch_pattern": "ez/{ticket}--{node}", "focus": "speed"},
		},
		"impl-b": {
			Agent: "dev-alt", On: []string{core.EventStageChanged}, When: `task.stage == "todo"`, Output: "push-to-source",
			Settings: map[string]any{"branch_pattern": "ez/{ticket}--{node}", "focus": "safety"},
		},
		"select": {
			Agent: "dev", On: []string{core.EventStageChanged}, When: `task.stage == "select"`, Output: "create-pr",
		},
	}
	if err := e.surf.Apply(context.Background(), e.def, core.Plan{}); err != nil {
		t.Fatal(err)
	}
	a := e.fake.byName("automations", "fx/impl-a/stage.changed@main")
	b := e.fake.byName("automations", "fx/impl-b/stage.changed@main")
	sel := e.fake.byName("automations", "fx/select/stage.changed@main")
	if a == nil || b == nil || sel == nil {
		t.Fatalf("expected 3 separate automations, got %v", e.fake.names("automations"))
	}
	aSpec, bSpec := a["spec"].(map[string]any), b["spec"].(map[string]any)
	aSet, bSet := aSpec["settings"].(map[string]any), bSpec["settings"].(map[string]any)
	if aSet["focus"] != "speed" || aSet["branch_pattern"] != "ez/{ticket}--{node}" {
		t.Fatalf("impl-a settings = %v", aSet)
	}
	if bSet["focus"] != "safety" || bSet["style"] != "minimal" {
		t.Fatalf("impl-b settings = %v", bSet)
	}
	if bSpec["agent"].(map[string]any)["harness"] != "codex" {
		t.Fatalf("impl-b agent = %v", bSpec["agent"])
	}
}
