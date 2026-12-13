package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
)

// writeDepsFactory builds a local factory with the default sqlite tracker and a waiting stage.
func writeDepsFactory(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "roles"), 0o755); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `name: deps-demo
surface: local
roles:
  dev: { prompt: roles/dev.md }
agents:
  dev: { role: dev, harness: shell }
environments:
  main: {}
surfaces:
  local:
    type: local
`
	workflowYAML := `stages:
  final: [done]
  waiting:
    ready:
      wait: 'task.blockers_closed'
  working:
    in-dev:
      node: implement
      timeout: 30m
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    outcomes:
      done:
        do: [{ stage.set: done }]
`
	for name, body := range map[string]string{
		"factory.yaml":  factoryYAML,
		"workflow.yaml": workflowYAML,
		"roles/dev.md":  "Do the task.\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func writeBatch(t *testing.T, dir string, entries string) string {
	t.Helper()
	path := filepath.Join(dir, "batch.json")
	if err := os.WriteFile(path, []byte(entries), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func submitBatch(t *testing.T, dir, batch string) (cli.SubmitResult, error) {
	t.Helper()
	out, errOut, err := execCLI(t, "-C", dir, "--json", "task", "submit", "--batch", batch)
	if err != nil {
		return cli.SubmitResult{}, err
	}
	var res cli.SubmitResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode submit: %v\n%s%s", err, out, errOut)
	}
	return res, nil
}

func TestTaskSubmitCreatesBatchInDependencyOrder(t *testing.T) {
	dir := writeDepsFactory(t)
	batch := writeBatch(t, dir, `[
  {"title": "Child", "key": "child", "blocked_by": ["base"]},
  {"title": "Base", "key": "base"}
]`)
	res, err := submitBatch(t, dir, batch)
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if len(res.Created) != 2 {
		t.Fatalf("created %+v", res.Created)
	}
	if res.Created[0].Title != "Base" || res.Created[1].Title != "Child" {
		t.Fatalf("a blocked entry must be created after its blocker, got %+v", res.Created)
	}
	if res.Created[0].ID == res.Created[1].ID {
		t.Fatalf("distinct ids expected, got %+v", res.Created)
	}
	// the child's blocked_by key resolved to the id the base entry created
	out, errOut, err := execCLI(t, "-C", dir, "--json", "task", "show", res.Created[1].ID)
	if err != nil {
		t.Fatalf("show child: %v\n%s", err, errOut)
	}
	var view cli.TaskShowView
	if err := json.Unmarshal([]byte(out), &view); err != nil {
		t.Fatalf("decode show: %v\n%s", err, out)
	}
	if len(view.Blockers) != 1 || view.Blockers[0].ID != res.Created[0].ID {
		t.Fatalf("child blockers = %+v, want the base id %s", view.Blockers, res.Created[0].ID)
	}
}

func TestTaskSubmitRefusesBatchCycleBeforeCreating(t *testing.T) {
	dir := writeDepsFactory(t)
	batch := writeBatch(t, dir, `[
  {"title": "A", "key": "a", "blocked_by": ["b"]},
  {"title": "B", "key": "b", "blocked_by": ["a"]}
]`)
	_, errOut, err := execCLI(t, "-C", dir, "task", "submit", "--batch", batch)
	if err == nil || !strings.Contains(err.Error(), "dependency cycle in --batch") {
		t.Fatalf("want a cycle error, got %v\n%s", err, errOut)
	}
	// Nothing was created: the next submit gets the first id.
	if out, errOut, err := execCLI(t, "-C", dir, "task", "submit", "First real task"); err != nil || !strings.Contains(out, "T-1") {
		t.Fatalf("cycle must create nothing: %v\n%s%s", err, out, errOut)
	}
}

func TestTaskSubmitBlockedBy(t *testing.T) {
	dir := writeDepsFactory(t)
	if out, errOut, err := execCLI(t, "-C", dir, "task", "submit", "Blocker"); err != nil || !strings.Contains(out, "T-1") {
		t.Fatalf("submit blocker: %v\n%s%s", err, out, errOut)
	}
	out, errOut, err := execCLI(t, "-C", dir, "task", "submit", "Dependent", "--blocked-by", "T-1")
	if err != nil || !strings.Contains(out, "T-2") {
		t.Fatalf("submit --blocked-by: %v\n%s%s", err, out, errOut)
	}
	shown, errOut, err := execCLI(t, "-C", dir, "--json", "task", "show", "T-2")
	if err != nil {
		t.Fatalf("show: %v\n%s", err, errOut)
	}
	var view cli.TaskShowView
	if err := json.Unmarshal([]byte(shown), &view); err != nil {
		t.Fatalf("decode show: %v\n%s", err, shown)
	}
	if len(view.Blockers) != 1 || view.Blockers[0].ID != "T-1" {
		t.Fatalf("blockers = %+v, want the --blocked-by ref T-1", view.Blockers)
	}
}

func TestTaskSubmitRefusesUnknownBlockedByBeforeCreating(t *testing.T) {
	dir := writeDepsFactory(t)
	batch := writeBatch(t, dir, `[
  {"title": "Typo", "blocked_by": ["T-404"]},
  {"title": "After"}
]`)
	_, errOut, err := execCLI(t, "-C", dir, "task", "submit", "--batch", batch)
	if err == nil || !strings.Contains(err.Error(), "blocked_by") {
		t.Fatalf("want an unknown blocked_by error, got %v\n%s", err, errOut)
	}
	if code := exitCode(err); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	// The refused batch created nothing, so the next submit gets the first id.
	if out, errOut, err := execCLI(t, "-C", dir, "task", "submit", "First real task"); err != nil || !strings.Contains(out, "T-1") {
		t.Fatalf("unknown blocked_by must create nothing: %v\n%s%s", err, out, errOut)
	}
	if _, errOut, err := execCLI(t, "-C", dir, "task", "submit", "Typo flag", "--blocked-by", "T-404"); err == nil || !strings.Contains(err.Error(), "blocked_by") {
		t.Fatalf("want an unknown --blocked-by error, got %v\n%s", err, errOut)
	}
}

func TestTaskShowJSONListsDependencyEdges(t *testing.T) {
	dir := writeDepsFactory(t)
	if _, errOut, err := execCLI(t, "-C", dir, "task", "submit", "Blocker"); err != nil {
		t.Fatalf("submit blocker: %v\n%s", err, errOut)
	}
	if _, errOut, err := execCLI(t, "-C", dir, "task", "submit", "Dependent", "--blocked-by", "T-1"); err != nil {
		t.Fatalf("submit dependent: %v\n%s", err, errOut)
	}
	edges := func(args ...string) []cli.TaskEdge {
		t.Helper()
		out, errOut, err := execCLI(t, args...)
		if err != nil {
			t.Fatalf("show: %v\n%s", err, errOut)
		}
		var view cli.TaskShowView
		if err := json.Unmarshal([]byte(out), &view); err != nil {
			t.Fatalf("decode show: %v\n%s", err, out)
		}
		return view.Blockers
	}
	if got := edges("-C", dir, "--json", "task", "show", "T-2"); len(got) != 1 || got[0].ID != "T-1" || got[0].Closed || got[0].Missing {
		t.Fatalf("blockers while T-1 is open = %+v", got)
	}
	if _, errOut, err := execCLI(t, "-C", dir, "task", "stage", "T-1", "done"); err != nil {
		t.Fatalf("close blocker: %v\n%s", err, errOut)
	}
	if got := edges("-C", dir, "--json", "task", "show", "T-2"); len(got) != 1 || !got[0].Closed {
		t.Fatalf("blockers after T-1 closed = %+v", got)
	}
	out, errOut, err := execCLI(t, "-C", dir, "task", "show", "T-2")
	if err != nil || !strings.Contains(out, "blockers: T-1 (closed)") {
		t.Fatalf("human output must list the edge: %v\n%s%s", err, out, errOut)
	}
}

// writeMarkdownDepsFactory builds a local factory on the markdown tracker, so a test can write
// graph shapes (cycles, dangling refs) that --batch refuses to create.
func writeMarkdownDepsFactory(t *testing.T, tasks map[string]string) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	files := map[string]string{
		"roles/dev.md": "Do the task.\n",
		"factory.yaml": `name: deps-graph
surface: local
trackers:
  md: { adapter: markdown, path: tasks }
roles:
  dev: { prompt: roles/dev.md }
agents:
  dev: { role: dev, harness: shell }
environments:
  main: { tracker: md }
surfaces:
  local:
    type: local
`,
		"workflow.yaml": `stages:
  final: [done]
  waiting:
    ready:
      wait: 'task.blockers_closed'
  working:
    in-dev:
      node: implement
      timeout: 30m
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    outcomes:
      done:
        do: [{ stage.set: done }]
`,
	}
	for name, body := range tasks {
		files[filepath.Join("tasks", name)] = body
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestDoctorReportsDependencyGraphProblems(t *testing.T) {
	dir := writeMarkdownDepsFactory(t, map[string]string{
		"T-1.md": "---\nid: T-1\ntitle: A\nstage: ready\nblockers: [T-2]\n---\nA\n",
		"T-2.md": "---\nid: T-2\ntitle: B\nstage: ready\nblockers: [T-1]\n---\nB\n",
		"T-4.md": "---\nid: T-4\ntitle: D\nstage: ready\nblockers: [T-5]\n---\nD\n",
		"T-5.md": "---\nid: T-5\ntitle: E\nstage: done\nclosed: true\n---\nE\n",
		"T-6.md": "---\nid: T-6\ntitle: F\nstage: ready\nblockers: [T-404]\n---\nF\n",
	})
	out, errOut, err := execCLI(t, "-C", dir, "--json", "doctor")
	var report cli.DoctorReport
	if jsonErr := json.Unmarshal([]byte(out), &report); jsonErr != nil {
		t.Fatalf("decode doctor: %v\n%s%s", jsonErr, out, errOut)
	}
	if err == nil || report.OK {
		t.Fatalf("doctor must fail on a broken graph: %v\n%s", err, out)
	}
	type want struct{ check, message string }
	for _, w := range []want{
		{"cycle", "dependency cycle"},
		{"dangling", "T-404"},
		{"stalled", "T-4"},
	} {
		found := false
		for _, f := range report.Findings {
			if strings.Contains(f.Message, w.message) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("want a finding about %q, got %+v", w.message, report.Findings)
		}
	}
}
