package harbor

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/evalkit"
)

func newEval(t *testing.T, cfg map[string]any) evalkit.Evaluator {
	t.Helper()
	ev, err := New("harbor", evalkit.EvalConfig{Adapter: "harbor", Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestPluginRegistersHarbor(t *testing.T) {
	r := core.NewRegistry()
	if Plugin().Name() != "eval-harbor" {
		t.Fatalf("name = %q", Plugin().Name())
	}
	if err := Plugin().Register(r); err != nil {
		t.Fatal(err)
	}
	ev, err := evalkit.Open(r, "bench", evalkit.EvalConfig{Adapter: "harbor"})
	if err != nil {
		t.Fatal(err)
	}
	if ev.Name() != "bench" {
		t.Fatalf("evaluator name = %q", ev.Name())
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	for _, cfg := range []map[string]any{{"binary": 3}, {"extra_args": "--x"}, {"extra_args": []any{"ok", 1}}} {
		if _, err := New("h", evalkit.EvalConfig{Config: cfg}); err == nil {
			t.Errorf("config %v: want error", cfg)
		}
	}
}

func TestExportTasksWritesHarborLayout(t *testing.T) {
	ev := newEval(t, nil)
	out := t.TempDir()
	tasks := []evalkit.EvalTaskSpec{
		{ID: "SF-12", Title: `Fix "quoted" bug`, Instruction: "Make the parser accept empty input.", RepoURL: "https://github.com/o/r\nRUN rm -rf /", BaseCommit: "abc123", FixRounds: 2, Outcome: "merged"},
		{ID: "SF-3", Title: "Custom verifier", Instruction: "Do it.", TestScript: "#!/bin/sh\necho 1 > /logs/verifier/reward.txt"},
	}
	dirs, err := ev.ExportTasks(context.Background(), out, tasks)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(out, "sf-12"), filepath.Join(out, "sf-3")}
	if !reflect.DeepEqual(dirs, want) {
		t.Fatalf("dirs = %v, want %v", dirs, want)
	}

	read := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(want[0], rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	ins := read("instruction.md")
	for _, s := range []string{`# Fix "quoted" bug`, "Task ID: SF-12", "2 fix round(s)", "Make the parser accept empty input."} {
		if !strings.Contains(ins, s) {
			t.Errorf("instruction.md missing %q:\n%s", s, ins)
		}
	}
	toml := read("task.toml")
	for _, s := range []string{"[metadata]", `id = "SF-12"`, `title = "Fix \"quoted\" bug"`, `repo_url = "https://github.com/o/r\nRUN rm -rf /"`, `base_commit = "abc123"`, "[verifier]\ntimeout_sec = ", "[agent]\ntimeout_sec = "} {
		if !strings.Contains(toml, s) {
			t.Errorf("task.toml missing %q:\n%s", s, toml)
		}
	}
	docker := read("environment/Dockerfile")
	if !strings.Contains(docker, "FROM golang:1.24\n") || !strings.Contains(docker, "WORKDIR /workspace\n") || !strings.Contains(docker, "# base_commit: abc123\n") {
		t.Errorf("Dockerfile:\n%s", docker)
	}
	for _, line := range strings.Split(docker, "\n") {
		if strings.HasPrefix(line, "RUN") {
			t.Errorf("repo URL injected a Dockerfile instruction:\n%s", docker)
		}
	}
	stub := read("tests/test.sh")
	if !strings.Contains(stub, "go test ./...") || !strings.Contains(stub, "/logs/verifier/reward.txt") {
		t.Errorf("default test.sh:\n%s", stub)
	}
	custom, err := os.ReadFile(filepath.Join(want[1], "tests", "test.sh"))
	if err != nil || string(custom) != tasks[1].TestScript+"\n" {
		t.Errorf("custom test.sh = %q, %v", custom, err)
	}
	for _, d := range want {
		fi, err := os.Stat(filepath.Join(d, "tests", "test.sh"))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o755 {
			t.Errorf("%s test.sh mode = %v", d, fi.Mode().Perm())
		}
	}
}

func TestExportTasksSlugsCannotEscape(t *testing.T) {
	ev := newEval(t, nil)
	root := t.TempDir()
	out := filepath.Join(root, "suite")
	dirs, err := ev.ExportTasks(context.Background(), out, []evalkit.EvalTaskSpec{{ID: "../../evil"}, {ID: "/abs/path"}, {ID: `..\win`}})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		if filepath.Dir(d) != out {
			t.Errorf("task dir %s is not directly under %s", d, out)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "evil")); !os.IsNotExist(err) {
		t.Errorf("traversal wrote outside the suite: %v", err)
	}
	for _, bad := range [][]evalkit.EvalTaskSpec{{{ID: ".."}}, {{ID: "../"}}, {{ID: ""}}, {{ID: "a/b"}, {ID: "a.b"}}} {
		if _, err := ev.ExportTasks(context.Background(), out, bad); err == nil {
			t.Errorf("tasks %v: want error", bad)
		}
	}
}

func TestExportTasksIsIdempotent(t *testing.T) {
	ev := newEval(t, nil)
	out := t.TempDir()
	tasks := []evalkit.EvalTaskSpec{{ID: "b"}, {ID: "a", Title: "first"}}
	first, err := ev.ExportTasks(context.Background(), out, tasks)
	if err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(out, "a", "tests", "stale.txt")
	if err := os.WriteFile(stale, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tasks[1].Title = "second"
	second, err := ev.ExportTasks(context.Background(), out, tasks)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) || !reflect.DeepEqual(second, []string{filepath.Join(out, "a"), filepath.Join(out, "b")}) {
		t.Fatalf("first %v, second %v", first, second)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale file survived re-export")
	}
	b, _ := os.ReadFile(filepath.Join(out, "a", "instruction.md"))
	if !strings.Contains(string(b), "# second") {
		t.Errorf("instruction not overwritten:\n%s", b)
	}
}

func TestRunDryRunBuildsCommand(t *testing.T) {
	suite := t.TempDir()
	jobs := t.TempDir()
	ev := newEval(t, map[string]any{
		"binary":     filepath.Join(t.TempDir(), "missing-harbor"), // must not be executed
		"agent":      "claude-code",
		"model":      "default-model",
		"extra_args": []any{"-n", "2"},
		"jobs_dir":   jobs,
	})
	rep, err := ev.Run(context.Background(), evalkit.EvalRunRequest{SuiteDir: suite, Candidate: "feat/x", Model: "override-model", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DryRun || rep.Evaluator != "harbor" || rep.Suite != suite || rep.Candidate != "feat/x" || rep.At.IsZero() {
		t.Fatalf("report = %+v", rep)
	}
	if filepath.Dir(rep.JobDir) != jobs || !strings.HasSuffix(rep.JobDir, "-feat-x") {
		t.Errorf("job dir = %s", rep.JobDir)
	}
	want := []string{rep.Command[0], "run", "-p", suite, "-o", rep.JobDir, "-a", "claude-code", "-m", "override-model", "-n", "2"}
	if !reflect.DeepEqual(rep.Command, want) || !strings.HasSuffix(rep.Command[0], "missing-harbor") {
		t.Errorf("command = %v, want %v", rep.Command, want)
	}
	if _, err := os.Stat(rep.JobDir); !os.IsNotExist(err) {
		t.Errorf("dry run created the job dir")
	}
}

func TestRunValidatesSuite(t *testing.T) {
	ev := newEval(t, nil)
	if _, err := ev.Run(context.Background(), evalkit.EvalRunRequest{DryRun: true}); err == nil {
		t.Error("empty suite: want error")
	}
	if _, err := ev.Run(context.Background(), evalkit.EvalRunRequest{SuiteDir: filepath.Join(t.TempDir(), "nope"), DryRun: true}); err == nil {
		t.Error("missing suite: want error")
	}
	// The evaluator's configured suite is the fallback.
	suite := t.TempDir()
	ev2, _ := New("h", evalkit.EvalConfig{Suite: suite})
	rep, err := ev2.Run(context.Background(), evalkit.EvalRunRequest{DryRun: true})
	if err != nil || rep.Suite != suite {
		t.Errorf("fallback suite: %+v, %v", rep, err)
	}
}

// fakeHarbor writes a shell script that mimics `harbor run`: it finds -o and writes a job dir.
func fakeHarbor(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake harbor is a shell script")
	}
	path := filepath.Join(t.TempDir(), "harbor")
	script := "#!/bin/sh\nout=\"\"\nwhile [ $# -gt 0 ]; do\n  if [ \"$1\" = \"-o\" ]; then out=\"$2\"; shift; fi\n  shift\ndone\njob=\"$out/job-1\"\n" + body
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunParsesHarborTrials(t *testing.T) {
	bin := fakeHarbor(t, `
mkdir -p "$job/sf-1__aaa/verifier" "$job/sf-2__bbb/verifier" "$job/sf-3__ccc/verifier" "$job/sf-4__ddd" "$job/sf-1__eee/verifier"
echo '{"id":"job-1","n_total_trials":5}' > "$job/result.json"
echo 1.0 > "$job/sf-1__aaa/verifier/reward.txt"
echo '{"reward":1.0,"cost_usd":0.25}' > "$job/sf-1__aaa/verifier/reward-details.json"
echo '{"task_name":"sf-1","trial_name":"sf-1__aaa","agent_result":{"cost_usd":1.0},"started_at":"2026-01-01T10:00:00.000000","finished_at":"2026-01-01T10:00:30.000000"}' > "$job/sf-1__aaa/result.json"
echo 1 > "$job/sf-1__eee/verifier/reward.txt"
echo 0 > "$job/sf-2__bbb/verifier/reward.txt"
echo '{"task_name":"sf-2","agent_result":{"cost_usd":0.5},"exception_info":{"exception_type":"AgentTimeoutError","exception_message":"timed out"}}' > "$job/sf-2__bbb/result.json"
echo '{"reward":0.4,"cost_usd":0.1}' > "$job/sf-3__ccc/verifier/reward-details.json"
echo '{"task_name":"sf-4","exception_info":{"exception_type":"EnvironmentStartError","exception_message":"docker failed"}}' > "$job/sf-4__ddd/result.json"
`)
	ev := newEval(t, map[string]any{"binary": bin, "jobs_dir": t.TempDir()})
	rep, err := ev.Run(context.Background(), evalkit.EvalRunRequest{SuiteDir: t.TempDir(), Candidate: "cand"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 4 || rep.Passed != 1 || math.Abs(rep.PassRate-0.25) > 1e-9 {
		t.Fatalf("passed %d/%d rate %v; tasks %+v", rep.Passed, rep.Total, rep.PassRate, rep.Tasks)
	}
	if math.Abs(rep.CostUSD-1.85) > 1e-9 {
		t.Errorf("cost = %v, want 1.85", rep.CostUSD)
	}
	ids := []string{}
	for _, task := range rep.Tasks {
		ids = append(ids, task.TaskID)
	}
	if !reflect.DeepEqual(ids, []string{"sf-1", "sf-2", "sf-3", "sf-4"}) {
		t.Fatalf("task ids = %v", ids)
	}
	sf1, sf2, sf3, sf4 := rep.Tasks[0], rep.Tasks[1], rep.Tasks[2], rep.Tasks[3]
	if !sf1.Passed || sf1.Reward != 1 || math.Abs(sf1.CostUSD-1.25) > 1e-9 || sf1.Duration.Seconds() != 30 {
		t.Errorf("sf-1 = %+v", sf1)
	}
	if sf2.Passed || sf2.CostUSD != 0.5 || !strings.Contains(sf2.Error, "timed out") {
		t.Errorf("sf-2 = %+v", sf2)
	}
	if sf3.Passed || sf3.Reward != 0.4 || sf3.CostUSD != 0.1 {
		t.Errorf("sf-3 = %+v", sf3)
	}
	if sf4.Passed || !strings.Contains(sf4.Error, "docker failed") {
		t.Errorf("sf-4 = %+v", sf4)
	}
}

func TestRunMergesAttemptsPerTask(t *testing.T) {
	bin := fakeHarbor(t, `
mkdir -p "$job/sf-1__a/verifier" "$job/sf-1__b/verifier"
echo 1 > "$job/sf-1__a/verifier/reward.txt"
echo 0 > "$job/sf-1__b/verifier/reward.txt"
`)
	ev := newEval(t, map[string]any{"binary": bin})
	rep, err := ev.Run(context.Background(), evalkit.EvalRunRequest{SuiteDir: t.TempDir(), OutputDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 1 || rep.Passed != 0 || rep.Tasks[0].Reward != 0.5 {
		t.Errorf("report = %+v", rep)
	}
}

func TestRunReadsJobSummaryTrials(t *testing.T) {
	bin := fakeHarbor(t, `
mkdir -p "$job"
echo '{"trial_results":[{"task_name":"sf-9","trial_name":"sf-9__x","verifier_result":{"rewards":{"reward":1.0}},"agent_result":{"cost_usd":0.3}}]}' > "$job/result.json"
`)
	ev := newEval(t, map[string]any{"binary": bin})
	rep, err := ev.Run(context.Background(), evalkit.EvalRunRequest{SuiteDir: t.TempDir(), OutputDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 1 || rep.Passed != 1 || rep.Tasks[0].TaskID != "sf-9" || rep.CostUSD != 0.3 {
		t.Errorf("report = %+v", rep)
	}
}

func TestRunReportsHarborFailure(t *testing.T) {
	bin := fakeHarbor(t, "echo 'bad suite layout' >&2\nexit 3\n")
	ev := newEval(t, map[string]any{"binary": bin})
	_, err := ev.Run(context.Background(), evalkit.EvalRunRequest{SuiteDir: t.TempDir(), OutputDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "bad suite layout") {
		t.Fatalf("err = %v", err)
	}
	empty := fakeHarbor(t, "mkdir -p \"$job\"\n")
	ev = newEval(t, map[string]any{"binary": empty})
	if _, err := ev.Run(context.Background(), evalkit.EvalRunRequest{SuiteDir: t.TempDir(), OutputDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "no trial results") {
		t.Fatalf("empty job err = %v", err)
	}
}

func report(cost float64, tasks ...evalkit.EvalTaskResult) evalkit.EvalReport {
	r := evalkit.EvalReport{Tasks: tasks, Total: len(tasks), CostUSD: cost}
	for _, t := range tasks {
		if t.Passed {
			r.Passed++
		}
	}
	if r.Total > 0 {
		r.PassRate = float64(r.Passed) / float64(r.Total)
	}
	return r
}

func TestCompareVerdicts(t *testing.T) {
	pass := func(id string) evalkit.EvalTaskResult { return evalkit.EvalTaskResult{TaskID: id, Passed: true} }
	fail := func(id string) evalkit.EvalTaskResult { return evalkit.EvalTaskResult{TaskID: id} }

	c := evalkit.CompareEval(report(1, pass("a"), fail("b"), fail("c")), report(1.5, pass("a"), pass("c"), pass("b")))
	if c.Verdict != "pass" || !reflect.DeepEqual(c.Improved, []string{"b", "c"}) || len(c.Regressed) != 0 || math.Abs(c.DeltaCost-0.5) > 1e-9 || math.Abs(c.DeltaRate-2.0/3) > 1e-9 {
		t.Errorf("pass: %+v", c)
	}

	// One regression outweighs an improvement, even at an equal pass rate.
	c = evalkit.CompareEval(report(2, pass("a"), pass("z"), fail("b")), report(1, fail("z"), pass("b"), pass("a")))
	if c.Verdict != "regress" || !reflect.DeepEqual(c.Regressed, []string{"z"}) || !reflect.DeepEqual(c.Improved, []string{"b"}) || math.Abs(c.DeltaRate) > 1e-9 || c.DeltaCost != -1 {
		t.Errorf("regress: %+v", c)
	}

	// A task that passed in the baseline and is missing from the candidate regressed.
	c = evalkit.CompareEval(report(0, pass("a"), pass("b")), report(0, pass("a")))
	if c.Verdict != "regress" || !reflect.DeepEqual(c.Regressed, []string{"b"}) {
		t.Errorf("missing task: %+v", c)
	}

	c = evalkit.CompareEval(report(1, pass("a"), fail("b")), report(1, fail("b"), pass("a")))
	if c.Verdict != "neutral" || len(c.Regressed) != 0 || len(c.Improved) != 0 || c.DeltaRate != 0 || c.DeltaCost != 0 {
		t.Errorf("neutral: %+v", c)
	}
}
