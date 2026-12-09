package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
)

const closerNode = `
  closer:
    agent: dev
    on: [ticket.closed]
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done: { do: [{ stage.set: done }] }
`

// cronNode is a node an Air schedule trigger starts; the rules of closeRules are bridged on Air.
const cronNode = `
  closer:
    agent: dev
    on: [schedule.tick]
    schedule: "*/10 * * * *"
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done: { do: [{ stage.set: done }] }
`

// closeRules: an always-true rule on every reconcile tick, and a rule only a probe of ticket.closed reaches.
const closeRules = `
  - id: always
    on: [schedule.tick]
    when: 'true'
    do: [{ label.set: seen }]
  - id: finish
    on: [ticket.closed]
    when: 'task.stage == "in-dev"'
    do: [{ stage.set: done }]
`

const queueNode = `
  implement:
    agent: dev
    on: [queue.message]
    output: read-only
    outcomes:
      done: { do: [{ stage.set: done }] }
`

// validateDef writes a factory with a local surface that declares the event kind queue.message
// (through an exec event source) and an Air surface that cannot serve it.
func validateDef(t *testing.T, airURL, nodes string, rules ...string) string {
	t.Helper()
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("AIR_API_TOKEN", "tok")
	t.Setenv("AIR_EVENT_KIND", "")
	dir := t.TempDir()
	tasks := filepath.Join(dir, "tasks")
	for _, d := range []string{tasks, filepath.Join(dir, "roles")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"roles/dev.md": "# Dev\n",
		"tasks/T-1.md": "---\nid: T-1\ntitle: Add\nstage: in-dev\n---\nBody\n",
		"factory.yaml": `
name: validate-test
surface: local
trackers:
  md: { adapter: markdown, path: ` + tasks + ` }
models: { cheap: gpt-6-luna }
roles:
  dev: { prompt: roles/dev.md }
agents:
  dev: { role: dev, model: cheap, harness: claude }
environments:
  main:
    tracker: md
    repos:
      - { name: app, url: https://github.com/acme/app.git, branch: main }
surfaces:
  local:
    type: local
    executor: worktree
    extra:
      exec_event_source: { command: ./queue-events, events: [queue.message] }
  air: { type: air, project_id: p1, extra: { base_url: ` + airURL + ` } }
executors:
  worktree: { type: worktree }
`,
		"workflow.yaml": "stages:\n  final: [done]\n  working:\n    in-dev: { node: closer, timeout: 30m }\nrules:" + strings.Join(rules, "") + "\nnodes:" + nodes,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func exitCode(err error) int {
	var ee *cli.ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}
	if err != nil {
		return -1
	}
	return 0
}

func TestValidateReportsPlacementPerSurface(t *testing.T) {
	// A node on queue.message (produced by local's exec_event_source) passes on local and fails on air.
	queueDir := validateDef(t, "http://127.0.0.1:1", queueNode)
	out, _, err := runCLI(t, "-C", queueDir, "validate", "--surface", "local")
	if err != nil || !strings.Contains(out, "validate: OK") || !strings.Contains(out, "queue.message") {
		t.Fatalf("local must accept exec_event_source kind: %v\n%s", err, out)
	}

	// Adding closer on ticket.closed (no producer on local or air) fails both surfaces.
	dir := validateDef(t, "http://127.0.0.1:1", closerNode+queueNode)
	out, _, err = runCLI(t, "-C", dir, "validate", "--all-surfaces")
	if exitCode(err) != 1 {
		t.Fatalf("want exit 1, got %v\n%s", err, out)
	}
	for _, want := range []string{
		"validate: FAIL",
		`node "implement" (environment main)`,
		`"queue.message" is not supported on surface "air"`,
		`node "closer" (environment main)`,
		`"ticket.closed" is not supported on surface "air"`,
		`"ticket.closed" is not supported on surface "local"`,
		"reconcile pass cannot start a node",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("text output lacks %q:\n%s", want, out)
		}
	}

	out, _, err = runCLI(t, "-C", dir, "--json", "validate", "--all-surfaces")
	if exitCode(err) != 1 {
		t.Fatalf("json: want exit 1, got %v", err)
	}
	var rep cli.ValidateReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	verdicts := map[string]string{}
	for _, s := range rep.Surfaces {
		for _, p := range s.Placements {
			if p.Part == "trigger" {
				verdicts[s.Surface+" "+p.Node+" "+p.Kind] = string(p.Verdict)
			}
		}
	}
	if rep.OK || len(rep.Surfaces) != 2 || verdicts["air closer ticket.closed"] != "unsupported" ||
		verdicts["local closer ticket.closed"] != "unsupported" ||
		verdicts["air implement queue.message"] != "unsupported" || verdicts["local implement queue.message"] != "native" {
		t.Fatalf("report = %+v\nverdicts = %v", rep, verdicts)
	}
}

func TestValidatePassesWhenEveryKindIsPlaced(t *testing.T) {
	bothRules := strings.ReplaceAll(closeRules, "ticket.closed", "comment.by_person")
	dir := validateDef(t, "http://127.0.0.1:1", cronNode, bothRules)
	out, _, err := runCLI(t, "-C", dir, "--json", "validate", "--all-surfaces")
	if err != nil {
		t.Fatalf("validate: %v\n%s", err, out)
	}
	var rep cli.ValidateReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil || !rep.OK {
		t.Fatalf("want ok report, got %v: %s", err, out)
	}
}

func TestValidateRejectsUnknownEventKind(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", strings.Replace(closerNode, "ticket.closed", "ticket.closd", 1))
	out, _, err := runCLI(t, "-C", dir, "validate")
	if exitCode(err) != 1 || !strings.Contains(out, `unknown event "ticket.closd"`) || !strings.Contains(out, `did you mean "ticket.closed"`) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if _, _, err := runCLI(t, "-C", dir, "doctor"); exitCode(err) != 1 {
		t.Fatalf("doctor must fail on the same error, got %v", err)
	}
}

func TestDeployRefusesUnsupportedTriggerBeforeAnyAirRequest(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	dir := validateDef(t, srv.URL, closerNode+queueNode)
	for _, args := range [][]string{{"deploy", "--plan"}, {"deploy"}} {
		_, _, err := runCLI(t, append([]string{"-C", dir, "--surface", "air"}, args...)...)
		if err == nil || !strings.Contains(err.Error(), `"queue.message" is not supported on surface "air"`) {
			t.Fatalf("%v: err = %v", args, err)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("Air got %d requests", n)
	}
}

// A rule that lists only a pollable kind never fires on Air from the schedule.tick of the reconcile
// pass alone; the pass must also probe the kind. Local has no such need.
func TestReconcilePassProbesBridgedKinds(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", cronNode, closeRules)
	out, _, err := runCLI(t, "-C", dir, "--surface", "air", "tick", "--all", "--dry-run")
	if err != nil || !strings.Contains(out, "stage.set") {
		t.Fatalf("the reconcile pass must probe ticket.closed: %v\n%s", err, out)
	}
	out, _, err = runCLI(t, "-C", dir, "--surface", "local", "tick", "--all", "--dry-run")
	if err != nil || strings.Contains(out, "stage.set") {
		t.Fatalf("local serves ticket.closed natively and needs no probe: %v\n%s", err, out)
	}
}

// The reconcile pass submits every trigger site of a task that has effects: the always-true rule of
// the tick must not starve the rule that only a probe reaches.
func TestReconcilePassSubmitsEveryTriggerSite(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", cronNode, closeRules)
	if out, _, err := runCLI(t, "-C", dir, "--surface", "air", "tick", "--all"); err != nil {
		t.Fatalf("tick --all: %v\n%s", err, out)
	}
	task, err := os.ReadFile(filepath.Join(dir, "tasks", "T-1.md"))
	if err != nil || !strings.Contains(string(task), "stage: done") {
		t.Fatalf("the probe rule must run after the tick rule: %v\n%s", err, task)
	}
}

// flakySurface fails the submit of task T-1 and takes every other one.
type flakySurface struct {
	core.Surface
	mu        sync.Mutex
	submitted []string
}

func (*flakySurface) Name() string { return "flaky" }
func (f *flakySurface) Submit(_ context.Context, _ core.Definition, d core.Delivery) (core.SubmitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submitted = append(f.submitted, d.Event.Task.ID)
	if d.Event.Task.ID == "T-1" {
		return core.SubmitResult{}, errors.New("air is down")
	}
	return core.SubmitResult{Tick: &core.TickResult{Event: d.Event}}, nil
}

type flakyPlugin struct{ surf *flakySurface }

func (flakyPlugin) Name() string { return "flaky" }
func (p flakyPlugin) Register(r *core.Registry) error {
	r.RegisterSurface("flaky", func(string, core.SurfaceConfig, *core.Registry) (core.Surface, error) { return p.surf, nil })
	return nil
}

// One failed submit does not abort the reconcile pass: the other tasks are still tried, and the
// pass returns the error after them.
func TestReconcilePassContinuesAfterAFailedSubmit(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", cronNode, closeRules)
	if err := os.WriteFile(filepath.Join(dir, "tasks", "T-2.md"), []byte("---\nid: T-2\ntitle: Two\nstage: in-dev\n---\nBody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	surf := &flakySurface{}
	var out, errBuf bytes.Buffer
	app, err := cli.NewApp(strings.NewReader(""), &out, &errBuf, flakyPlugin{surf})
	if err != nil {
		t.Fatal(err)
	}
	err = app.Run(context.Background(), []string{"-C", dir, "--surface", "flaky", "tick", "--all"})
	if err == nil || !strings.Contains(err.Error(), "air is down") || !strings.Contains(err.Error(), "T-1") {
		t.Fatalf("want the failed submit returned after the pass, got %v", err)
	}
	if !slices.Contains(surf.submitted, "T-2") {
		t.Fatalf("submitted = %v: T-2 was never tried", surf.submitted)
	}
}

// An over-budget prompt and a skill pin that does not match its files fail validate on every
// surface, not only on local, because the shared runtime validation runs them for all surfaces.
func TestValidateRunsPromptBudgetAndSkillPinOnEverySurface(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", closerNode)
	appendFile(t, dir, "workflow.yaml", "settings:\n  limits:\n    prompt_lines: { agents_md: 2 }\n")
	appendFile(t, dir, "factory.yaml", "skills:\n  s1: { path: skills/s1, sha256: "+strings.Repeat("0", 64)+" }\n")
	for name, body := range map[string]string{"AGENTS.md": "a\nb\nc\n", "skills/s1/SKILL.md": "one"} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, surface := range []string{"air", "local"} {
		out, _, err := runCLI(t, "-C", dir, "validate", "--surface", surface)
		if exitCode(err) != 1 || !strings.Contains(out, "AGENTS.md: 3 lines exceeds agents_md budget of 2") ||
			!strings.Contains(out, `skill "s1": sha256 mismatch`) {
			t.Errorf("surface %s: err = %v, want budget and pin failures\n%s", surface, err, out)
		}
	}
}

func appendFile(t *testing.T, dir, name, extra string) {
	t.Helper()
	p := filepath.Join(dir, name)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(b, extra...), 0o644); err != nil {
		t.Fatal(err)
	}
}
