package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/markdown"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/sqlite"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

var now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

type fakeVCS struct{}

func (fakeVCS) Name() string { return "gh" }
func (fakeVCS) ReadPR(_ context.Context, repo core.RepoSpec, branch string) (*vcs.PRFacts, error) {
	return &vcs.PRFacts{Number: 7, Repo: repo.Name, Branch: branch, Head: "abc123", CI: "green", URL: "https://example.com/pr/7"}, nil
}
func (fakeVCS) PushBranch(context.Context, string, string) (string, error) { return "", nil }
func (fakeVCS) Apply(context.Context, core.Effect) error                   { return nil }

// slowVCS answers like fakeVCS after a delay and counts reads, so a test can tell
// overlapping reads from cached ones.
type slowVCS struct {
	delay time.Duration
	calls atomic.Int64
}

func (*slowVCS) Name() string { return "gh" }
func (s *slowVCS) ReadPR(ctx context.Context, repo core.RepoSpec, branch string) (*vcs.PRFacts, error) {
	s.calls.Add(1)
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return fakeVCS{}.ReadPR(ctx, repo, branch)
}
func (*slowVCS) PushBranch(context.Context, string, string) (string, error) { return "", nil }
func (*slowVCS) Apply(context.Context, core.Effect) error                   { return nil }

type env struct {
	srv     *Server
	state   *statekit.StateDir
	journal interface {
		core.DeliveryJournal
		runtimekit.RunStore
	}
	base  string
	tasks string
}

func setup(t *testing.T) env {
	t.Helper()
	return setupN(t, 2, fakeVCS{})
}

// setupN builds a factory with n tasks (T-1 slow, the rest fresh) on the given VCS adapter.
func setupN(t *testing.T, n int, adapter vcs.VCS) env {
	t.Helper()
	dir := t.TempDir()
	factory := `
name: demo
surface: local
owner: me
trackers:
  md: { adapter: markdown, path: ` + filepath.Join(dir, "tasks") + ` }
vcs:
  gh: { adapter: fake-vcs }
agents:
  dev: { harness: shell }
environments:
  main:
    tracker: md
    vcs: gh
    repos:
      - { name: app, url: "https://example.com/app.git", write: true }
`
	workflow := `
stages:
  final: [done]
  waiting:
    blocked: { wait: 'task.stage != "blocked"' }
  working:
    in-dev: { node: implement, timeout: 30m }
    in-review: { node: review, timeout: 1h }
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    outcomes:
      done:
        do:
          - stage.set: in-review
  review:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-review"'
    outcomes:
      approve:
        do:
          - stage.set: done
`
	must(t, os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factory), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflow), 0o644))
	def, err := core.LoadDefinition(dir)
	must(t, err)
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{trackerkit.Plugin(), vcs.Plugin(), runtimekit.Plugin(), markdown.Plugin(), sqlite.Plugin()} {
		must(t, reg.Register(p))
	}
	vcs.RegisterAdapter(reg, "fake-vcs", func(string, vcs.Config) (vcs.VCS, error) { return adapter, nil })
	cw, err := core.Compile(def, reg)
	must(t, err)
	eng, err := core.NewEngine(cw, reg, core.EngineOptions{})
	must(t, err)

	base := filepath.Join(dir, "factories")
	sd := statekit.NewStateDirAt(filepath.Join(base, "demo"), "demo")
	must(t, sd.Init(dir))
	dj, err := reg.NewJournal("sqlite", core.JournalConfig{Path: sd.File(statekit.DefaultJournalFile)})
	must(t, err)
	t.Cleanup(func() { dj.Close() })
	j := dj.(interface {
		core.DeliveryJournal
		runtimekit.RunStore
	})

	writeTask(t, filepath.Join(dir, "tasks"), "T-1", "Slow task", "in-dev", now.Add(-2*time.Hour))
	if n > 1 {
		writeTask(t, filepath.Join(dir, "tasks"), "T-2", "Fresh task", "in-dev", now.Add(-5*time.Minute))
	}
	for i := 3; i <= n; i++ {
		id := fmt.Sprintf("T-%d", i)
		writeTask(t, filepath.Join(dir, "tasks"), id, "Task "+id, "in-dev", now.Add(-5*time.Minute))
	}

	ok, err := j.ClaimRun(context.Background(), runtimekit.RunRecord{
		RunID: "run-1", Factory: "demo", Environment: "main", Tracker: "md", TaskID: "T-1",
		Node: "implement", State: core.RunStateRunning, StartedAt: now.Add(-time.Hour),
	})
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	return env{
		srv: NewServer(Options{Engine: eng, Journal: j, StateDir: sd, FactoriesBaseDir: base,
			JournalOpener: func(name string) (RunJournal, error) {
				j, err := reg.NewJournal("sqlite", core.JournalConfig{Path: statekit.NewStateDirAt(filepath.Join(base, name), name).File(statekit.DefaultJournalFile)})
				if err != nil {
					return nil, err
				}
				return j.(RunJournal), nil
			}, Now: func() time.Time { return now }}),
		state: sd, journal: j, base: base, tasks: filepath.Join(dir, "tasks"),
	}
}

func writeTask(t *testing.T, dir, id, title, stage string, since time.Time) {
	t.Helper()
	must(t, os.MkdirAll(dir, 0o755))
	body := "---\nid: " + id + "\ntitle: " + title + "\nstage: " + stage +
		"\nstage_since: " + since.Format(time.RFC3339) +
		"\nhistory:\n  - { stage: todo, at: " + since.Add(-time.Hour).Format(time.RFC3339) + " }\n  - { stage: " + stage + ", at: " + since.Format(time.RFC3339) + ", by: factory }" +
		"\ncomments:\n  - { id: c1, author: alice, body: hello there, created_at: " + since.Format(time.RFC3339) + " }\n---\n\nBody of " + id + "\n"
	must(t, os.WriteFile(filepath.Join(dir, id+".md"), []byte(body), 0o644))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec
}

func getJSON(t *testing.T, h http.Handler, path string, v any) {
	t.Helper()
	rec := get(t, h, path)
	if rec.Code != 200 {
		t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
	}
	must(t, json.Unmarshal(rec.Body.Bytes(), v))
}

func TestIndexServed(t *testing.T) {
	rec := get(t, setup(t).srv.Handler(), "/")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "/api/factory") || strings.Contains(rec.Body.String(), snapshotMarker) {
		t.Fatalf("bad index: %d", rec.Code)
	}
}

func TestFactoryInfo(t *testing.T) {
	e := setup(t)
	var f FactoryInfo
	getJSON(t, e.srv.Handler(), "/api/factory", &f)
	if f.Name != "demo" || f.Surface != "local" || f.ActiveRuns != 1 || len(f.Environments) != 1 {
		t.Fatalf("summary: %+v", f)
	}
	stages := map[string]StageInfo{}
	for _, s := range f.Stages {
		stages[s.Name] = s
	}
	if s := stages["in-dev"]; s.Kind != "working" || s.Owner != "implement" || s.TimeoutMinutes != 30 {
		t.Fatalf("in-dev: %+v", s)
	}
	if stages["done"].Kind != "final" || stages["blocked"].Kind != "waiting" {
		t.Fatalf("stages: %+v", stages)
	}
	if len(f.Workflow.Nodes) != 2 {
		t.Fatalf("nodes: %+v", f.Workflow.Nodes)
	}
	want := map[Edge]bool{
		{From: "in-dev", To: "implement", Kind: "owns"}:                   false,
		{From: "implement", To: "in-review", Kind: "sets", Label: "done"}: false,
		{From: "review", To: "done", Kind: "sets", Label: "approve"}:      false,
	}
	for _, e := range f.Workflow.Edges {
		if _, ok := want[e]; ok {
			want[e] = true
		}
	}
	for e, seen := range want {
		if !seen {
			t.Fatalf("missing edge %+v in %+v", e, f.Workflow.Edges)
		}
	}
}

func TestTasksOverdue(t *testing.T) {
	e := setup(t)
	var ti TasksInfo
	getJSON(t, e.srv.Handler(), "/api/tasks", &ti)
	if ti.Total != 2 || ti.Overdue != 1 || len(ti.Errors) != 0 {
		t.Fatalf("tasks: %+v", ti)
	}
	cards := map[string]TaskCard{}
	for _, g := range ti.Stages {
		if g.Stage != "in-dev" || g.Kind != "working" {
			t.Fatalf("group: %+v", g)
		}
		for _, c := range g.Tasks {
			cards[c.ID] = c
		}
	}
	slow, fresh := cards["T-1"], cards["T-2"]
	if !slow.Overdue || slow.StageAgeMinutes != 120 || slow.TimeoutMinutes != 30 {
		t.Fatalf("slow: %+v", slow)
	}
	if fresh.Overdue || fresh.StageAgeMinutes != 5 {
		t.Fatalf("fresh: %+v", fresh)
	}
	if slow.PR == nil || slow.PR.Number != 7 || slow.PR.CI != "green" || slow.PR.Head != "abc123" || slow.PR.URL == "" {
		t.Fatalf("pr: %+v", slow.PR)
	}
	raw := get(t, e.srv.Handler(), "/api/tasks").Body.String()
	if strings.Count(raw, `"overdue":true`) != 1 {
		t.Fatalf("expected exactly one overdue flag: %s", raw)
	}
}

func TestTasksSkipStagesOutsideWorkflow(t *testing.T) {
	e := setup(t)
	writeTask(t, e.tasks, "T-3", "Legacy approved", "approved", now.Add(-time.Minute))
	var ti TasksInfo
	getJSON(t, e.srv.Handler(), "/api/tasks", &ti)
	if ti.Total != 2 || ti.Overdue != 1 {
		t.Fatalf("tasks: %+v", ti)
	}
	for _, g := range ti.Stages {
		if g.Stage != "in-dev" {
			t.Fatalf("group for a stage outside workflow.stages: %+v", g)
		}
	}
}

func TestTasksReadsPRsInParallel(t *testing.T) {
	slow := &slowVCS{delay: 250 * time.Millisecond}
	e := setupN(t, 20, slow)

	start := time.Now()
	var got TasksInfo
	getJSON(t, e.srv.Handler(), "/api/tasks", &got)
	elapsed := time.Since(start)

	if got.Total != 20 || got.Overdue != 1 || len(got.Errors) != 0 {
		t.Fatalf("tasks: total=%d overdue=%d errors=%v", got.Total, got.Overdue, got.Errors)
	}
	if n := slow.calls.Load(); n != 20 {
		t.Fatalf("ReadPR calls = %d, want one per task (20): reads did not all happen", n)
	}
	if elapsed >= 2*time.Second {
		t.Fatalf("20 x 250ms task reads took %v, want < 2s (reads must overlap)", elapsed)
	}

	// Card order must stay the listing order, not the completion order.
	tr, ok := e.srv.opts.Engine.Tracker("md")
	if !ok {
		t.Fatal("no md tracker")
	}
	refs, err := tr.ListActive(context.Background(), nil)
	must(t, err)
	var listed, cards []string
	for _, ref := range refs {
		listed = append(listed, ref.ID)
	}
	for _, g := range got.Stages {
		for _, c := range g.Tasks {
			cards = append(cards, c.ID)
		}
	}
	if strings.Join(cards, ",") != strings.Join(listed, ",") {
		t.Fatalf("card order = %v, want listing order %v", cards, listed)
	}

	// Identical content to a run with no delay: parallel reads must not change output.
	var fast TasksInfo
	getJSON(t, setupN(t, 20, fakeVCS{}).srv.Handler(), "/api/tasks", &fast)
	dropURLs(&got)
	dropURLs(&fast)
	gotJSON, err := json.Marshal(got)
	must(t, err)
	fastJSON, err := json.Marshal(fast)
	must(t, err)
	if !bytes.Equal(gotJSON, fastJSON) {
		t.Fatalf("parallel result differs from serial-shaped result:\n%s\n%s", gotJSON, fastJSON)
	}
}

// dropURLs clears the markdown tracker's file-path URLs, which differ per temp dir.
func dropURLs(info *TasksInfo) {
	for gi := range info.Stages {
		for ti := range info.Stages[gi].Tasks {
			info.Stages[gi].Tasks[ti].URL = ""
		}
	}
}

func TestTaskDetail(t *testing.T) {
	e := setup(t)
	var d TaskDetail
	getJSON(t, e.srv.Handler(), "/api/tasks/md/T-1", &d)
	if d.Task.ID != "T-1" || d.Task.Stage != "in-dev" || d.PR == nil || d.PR.Number != 7 {
		t.Fatalf("detail: %+v", d)
	}
	if d.Labels == nil || !strings.Contains(d.Body, "Body of T-1") {
		t.Fatalf("labels/body missing on TaskDetail: labels=%v body=%q", d.Labels, d.Body)
	}
	if len(d.History) != 2 || d.History[1].Stage != "in-dev" {
		t.Fatalf("history: %+v", d.History)
	}
	if len(d.Comments) != 1 || d.Comments[0].Author != "alice" {
		t.Fatalf("comments: %+v", d.Comments)
	}
	if len(d.Runs) != 1 || d.Runs[0].RunID != "run-1" || d.Runs[0].State != "running" {
		t.Fatalf("runs: %+v", d.Runs)
	}
	getJSON(t, e.srv.Handler(), "/api/tasks/md/T-2", &d)
	if len(d.Runs) != 0 {
		t.Fatalf("T-2 must have no runs: %+v", d.Runs)
	}
	if c := get(t, e.srv.Handler(), "/api/tasks/nope/T-1").Code; c != 404 {
		t.Fatalf("unknown tracker: %d", c)
	}
	if c := get(t, e.srv.Handler(), "/api/tasks/md/MISSING").Code; c != 404 {
		t.Fatalf("missing task: %d", c)
	}
}

func TestRunLogs(t *testing.T) {
	e := setup(t)
	logDir := filepath.Join(e.state.LogsDir(), "run-1")
	must(t, os.MkdirAll(logDir, 0o755))
	must(t, os.WriteFile(filepath.Join(logDir, "output.log"), []byte("hello from agent\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(e.state.Root(), "secret.txt"), []byte("secret"), 0o644))
	h := e.srv.Handler()

	if rec := get(t, h, "/api/runs/run-1/logs"); rec.Code != 200 || rec.Body.String() != "hello from agent\n" {
		t.Fatalf("logs: %d %q", rec.Code, rec.Body)
	}
	if c := get(t, h, "/api/runs/nope/logs").Code; c != 404 {
		t.Fatalf("missing log: %d", c)
	}
	for _, id := range []string{"..%2Fsecret.txt", "..%2F..%2Fowner", "a%2Fb", "%2E%2E%5Csecret.txt"} {
		rec := get(t, h, "/api/runs/"+id+"/logs")
		if rec.Code != 400 {
			t.Fatalf("run id %q: want 400, got %d %q", id, rec.Code, rec.Body)
		}
	}
}

func TestFactoriesListing(t *testing.T) {
	e := setup(t)
	other := statekit.NewStateDirAt(filepath.Join(e.base, "other"), "other")
	must(t, other.Init("elsewhere"))

	var list []FactoryEntry
	getJSON(t, e.srv.Handler(), "/api/factories", &list)
	if len(list) != 2 || list[0].Name != "demo" || list[1].Name != "other" {
		t.Fatalf("list: %+v", list)
	}
	if !list[0].Current || list[0].Runs != 1 || list[0].ActiveRuns != 1 || list[0].LastRunAt == nil {
		t.Fatalf("demo: %+v", list[0])
	}
	if list[1].Current || list[1].Owner != "elsewhere" || list[1].Runs != 0 {
		t.Fatalf("other: %+v", list[1])
	}
	// Without a base dir the list is an empty JSON array.
	rec := get(t, NewServer(Options{Engine: e.srv.opts.Engine}).Handler(), "/api/factories")
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty: %q", rec.Body)
	}
}

func TestExport(t *testing.T) {
	e := setup(t)
	out := filepath.Join(t.TempDir(), "site")
	must(t, e.srv.Export(context.Background(), out))

	raw, err := os.ReadFile(filepath.Join(out, "data.json"))
	must(t, err)
	var snap SnapshotData
	must(t, json.Unmarshal(raw, &snap))
	if snap.Factory.Name != "demo" || snap.Tasks.Total != 2 || len(snap.Runs) != 1 || len(snap.Factories) != 1 {
		t.Fatalf("snapshot: %+v", snap)
	}
	if d, ok := snap.Details["md/T-1"]; !ok || len(d.Runs) != 1 {
		t.Fatalf("details: %+v", snap.Details)
	}

	page, err := os.ReadFile(filepath.Join(out, "index.html"))
	must(t, err)
	s := string(page)
	if strings.Contains(s, snapshotMarker) || !strings.Contains(s, `<script id="snapshot" type="application/json">`) {
		t.Fatal("snapshot not inlined")
	}
	start := strings.Index(s, `type="application/json">`) + len(`type="application/json">`)
	var inline SnapshotData
	must(t, json.Unmarshal([]byte(s[start:start+strings.Index(s[start:], "</script>")]), &inline))
	if inline.Factory.Name != "demo" {
		t.Fatalf("inline snapshot: %+v", inline.Factory)
	}
}
