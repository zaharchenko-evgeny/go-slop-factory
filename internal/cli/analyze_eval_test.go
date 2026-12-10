package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/analyze"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/evalkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	obsjsonl "github.com/zaharchenko-evgeny/go-slop-factory/plugins/observers/jsonl"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func writeAnalyzeEvalFactory(t *testing.T, harborEnabled bool, harborBin string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	telPath := filepath.Join(dir, "telemetry.jsonl")
	enabledStr := "false"
	if harborEnabled {
		enabledStr = "true"
	}
	binLine := ""
	if harborBin != "" {
		binLine = "    binary: " + harborBin + "\n"
	}
	factoryYAML := "name: obs-cli-test\n" +
		"surface: local\n" +
		"trackers:\n" +
		"  tasks:\n" +
		"    adapter: markdown\n" +
		"    path: " + filepath.Join(dir, "tasks") + "\n" +
		"observers:\n" +
		"  - name: otel\n" +
		"    enabled: true\n" +
		"  - name: jsonl\n" +
		"    enabled: true\n" +
		"    path: " + telPath + "\n" +
		"evaluators:\n" +
		"  harbor:\n" +
		"    adapter: harbor\n" +
		"    enabled: " + enabledStr + "\n" +
		"    suite: " + filepath.Join(dir, "suite") + "\n" +
		binLine +
		"roles:\n" +
		"  dev:\n" +
		"    prompt: roles/dev/role.md\n" +
		"agents:\n" +
		"  dev: { role: dev, harness: shell }\n" +
		"environments:\n" +
		"  main:\n" +
		"    tracker: tasks\n"
	workflowYAML := `stages:
  final: [done]
  working:
    in-dev: { node: work, timeout: 10m }
nodes:
  work:
    agent: dev
    environments: [main]
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    outcomes:
      done: { do: [{ stage.set: done }] }
`
	if err := os.MkdirAll(filepath.Join(dir, "roles", "dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "suite"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "dev", "role.md"), []byte("work"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, telPath
}

func runCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	app, err := NewApp(strings.NewReader(""), &stdout, &stderr)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	err = app.Run(context.Background(), args)
	return stdout.String(), stderr.String(), err
}

func TestCLIPluginsListsObserversAndEvaluators(t *testing.T) {
	out, _, err := runCLI(t, "--json", "plugins")
	if err != nil {
		t.Fatalf("plugins: %v", err)
	}
	var payload struct {
		Observers  []string `json:"observers"`
		Evaluators []string `json:"evaluators"`
		RunStats   []string `json:"run_stats"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if strings.Join(payload.Observers, ",") != "decisions,jsonl,otel" {
		t.Fatalf("observers = %v", payload.Observers)
	}
	if strings.Join(payload.Evaluators, ",") != "harbor" {
		t.Fatalf("evaluators = %v", payload.Evaluators)
	}
	if strings.Join(payload.RunStats, ",") != "air,sqlite" {
		t.Fatalf("run_stats = %v", payload.RunStats)
	}
}

func TestCLIAnalyzeReadsTelemetryAndProducesSuggestions(t *testing.T) {
	dir, telPath := writeAnalyzeEvalFactory(t, false, "")
	now := time.Now().UTC()

	obs, err := obsjsonl.New("jsonl", map[string]any{"path": telPath})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		_, _, end := obs.StartRun(context.Background(), core.RunStartObservation{
			RunID: core.RunID("r" + string(rune('1'+i))), Factory: "obs-cli-test", Node: "work",
			Agent: "dev", Model: "sonnet", Harness: "claude", At: now.Add(-time.Hour),
		})
		st := core.RunStateFailed
		if i == 0 {
			st = core.RunStateSucceeded
		}
		end(core.RunEndObservation{
			RunID: core.RunID("r" + string(rune('1'+i))), Factory: "obs-cli-test", Node: "work",
			Agent: "dev", Model: "sonnet", Harness: "claude", State: st, Outcome: "failed",
			Duration: 30 * time.Second, At: now.Add(-30 * time.Minute),
		})
	}
	if err := obs.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	out, _, err := runCLI(t, "-C", dir, "--json", "analyze", "--window", "7d")
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	var rep analyze.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal analyze: %v\n%s", err, out)
	}
	if rep.TotalRuns != 4 {
		t.Fatalf("TotalRuns = %d, want 4", rep.TotalRuns)
	}
	if len(rep.Suggestions) == 0 || rep.Suggestions[0].Category != "reliability" {
		t.Fatalf("expected reliability suggestion, got %+v", rep.Suggestions)
	}
}

func TestCLIEvalDisabledByDefaultAndForceable(t *testing.T) {
	dir, _ := writeAnalyzeEvalFactory(t, false, "")
	_, _, err := runCLI(t, "-C", dir, "eval", "run", "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("want disabled error, got %v", err)
	}

	out, _, err := runCLI(t, "-C", dir, "--json", "eval", "run", "--force", "--dry-run", "--candidate", "pr-1")
	if err != nil {
		t.Fatalf("eval run --force --dry-run: %v", err)
	}
	var rep evalkit.EvalReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal eval report: %v\n%s", err, out)
	}
	if !rep.DryRun || rep.Evaluator != "harbor" || len(rep.Command) == 0 {
		t.Fatalf("unexpected dry-run report: %+v", rep)
	}
}

func TestCLIEvalExportRunCompareAndObserveEval(t *testing.T) {
	fakeBin := filepath.Join(t.TempDir(), "fake-harbor.sh")
	script := `#!/bin/sh
out=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
mkdir -p "$out/t1/verifier"
echo "1" > "$out/t1/verifier/reward.txt"
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	dir, telPath := writeAnalyzeEvalFactory(t, true, fakeBin)

	// Export from tasks-file
	tasksJSON := filepath.Join(dir, "tasks.json")
	if err := os.WriteFile(tasksJSON, []byte(`[{"id":"t1","title":"Fix bug","instruction":"fix it"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	expOut := filepath.Join(dir, "exported")
	if _, _, err := runCLI(t, "-C", dir, "eval", "export", "--tasks-file", tasksJSON, "--out", expOut); err != nil {
		t.Fatalf("eval export: %v", err)
	}
	if _, err := os.Stat(filepath.Join(expOut, "t1", "instruction.md")); err != nil {
		t.Fatalf("exported task missing: %v", err)
	}

	// Run and write report
	candReport := filepath.Join(dir, "cand.json")
	out, _, err := runCLI(t, "-C", dir, "--json", "eval", "run", "--suite", expOut, "--candidate", "pr-2", "--report-out", candReport)
	if err != nil {
		t.Fatalf("eval run: %v", err)
	}
	var rep evalkit.EvalReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rep.Passed != 1 || rep.Total != 1 {
		t.Fatalf("unexpected eval run result: %+v", rep)
	}

	// Verify ObserveEval wrote to JSONL observer
	recs, err := analyze.LoadJSONL(telPath)
	if err != nil {
		t.Fatalf("LoadJSONL: %v", err)
	}
	foundEval := false
	for _, r := range recs {
		if r.Type == observerkit.TelemetryTypeEval && r.Eval != nil && r.Eval.Candidate == "pr-2" && r.Eval.Passed == 1 {
			foundEval = true
		}
	}
	if !foundEval {
		t.Fatalf("expected ObserveEval record in %s, got %+v", telPath, recs)
	}

	// Compare regression exits with code 1
	baseReport := filepath.Join(dir, "base.json")
	baseBytes, _ := json.Marshal(evalkit.EvalReport{
		Evaluator: "harbor", Candidate: "main", Total: 2, Passed: 2, PassRate: 1.0,
		Tasks: []evalkit.EvalTaskResult{{TaskID: "t1", Passed: true, Reward: 1}, {TaskID: "t2", Passed: true, Reward: 1}},
	})
	if err := os.WriteFile(baseReport, baseBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err = runCLI(t, "-C", dir, "eval", "compare", "--baseline", baseReport, "--candidate", candReport)
	var exitErr *ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 1 {
		t.Fatalf("expected ExitError code 1 on regression, got %v", err)
	}
}

func TestCLIEmptyAnalyzeUsesEmptyArraysNotNull(t *testing.T) {
	dir, _ := writeAnalyzeEvalFactory(t, false, "")
	t.Setenv("FACTORY_STATE", t.TempDir())
	out, _, err := runCLI(t, "-C", dir, "analyze", "--json")
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	for _, want := range []string{`"sources": []`, `"nodes": []`, `"stages": []`, `"tasks": []`, `"evals": []`, `"suggestions": []`} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %s in analyze JSON:\n%s", want, out)
		}
	}
}

func TestCLIOutcomeTwiceRecordsTwoRunsAndBeginWritesNoHalfRun(t *testing.T) {
	dir, telPath := writeAnalyzeEvalFactory(t, false, "")
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("FACTORY_OUT", "")
	t.Setenv("FACTORY_RUN_ID", "") // two CLI calls must record two runs, also when the suite runs inside a factory run
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	taskFile := filepath.Join(tasksDir, "1.md")
	taskContent := "---\nid: \"1\"\ntitle: Fix parser\nstage: in-dev\n---\nParser drops trailing quote.\n"
	if err := os.WriteFile(taskFile, []byte(taskContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// begin should not write any half-run record to telemetry.
	if _, _, err := runCLI(t, "-C", dir, "begin", "--env", "main", "--task", "1", "--node", "work"); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if recs, err := analyze.LoadJSONL(telPath); err != nil || len(recs) != 0 {
		t.Fatalf("begin should not emit half-run records, got %+v (err=%v)", recs, err)
	}

	// Two outcome --apply rounds should record two distinct runs and fix_rounds=1.
	for i := 0; i < 2; i++ {
		if err := os.WriteFile(taskFile, []byte(taskContent), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := runCLI(t, "-C", dir, "outcome", "done", "--apply", "--env", "main", "--task", "1", "--node", "work"); err != nil {
			t.Fatalf("outcome %d: %v", i, err)
		}
	}

	out, _, err := runCLI(t, "-C", dir, "analyze", "--json")
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	var rep analyze.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rep.TotalRuns != 2 {
		t.Fatalf("TotalRuns = %d, want 2", rep.TotalRuns)
	}
	if len(rep.Tasks) != 1 || rep.Tasks[0].FixRounds != 1 {
		t.Fatalf("expected 1 task with fix_rounds=1, got %+v", rep.Tasks)
	}
}

func TestCLIEvalExportReadsTrackerBodyNotRunNote(t *testing.T) {
	dir, _ := writeAnalyzeEvalFactory(t, true, "")
	t.Setenv("FACTORY_STATE", t.TempDir())
	tasksDir := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(tasksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tasksDir, "7.md"), []byte("---\nid: \"7\"\ntitle: Real tracker title\nstage: done\n---\nReal tracker body with secret ghp_123456789012345678901234567890123456.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sd, err := statekit.NewStateDir("obs-cli-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sd.Root(), 0o755); err != nil {
		t.Fatal(err)
	}
	app, err := NewApp(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	j, err := app.Reg.NewJournal("sqlite", core.JournalConfig{Path: sd.File(statekit.DefaultJournalFile)})
	if err != nil {
		t.Fatal(err)
	}
	runs := j.(runtimekit.RunStore)
	for _, rid := range []core.RunID{"r1", "r2"} {
		if _, err := runs.ClaimRun(context.Background(), runtimekit.RunRecord{
			RunID: rid, Factory: "obs-cli-test", Environment: "main", Tracker: "tasks", TaskID: "7", Node: "work",
		}); err != nil {
			t.Fatal(err)
		}
		if err := runs.FinishRun(context.Background(), rid, core.RunStateFailed, "failed", "RAW_STDERR_SHOULD_NOT_LEAK"); err != nil {
			t.Fatal(err)
		}
	}
	j.Close()

	expOut := filepath.Join(dir, "harvested")
	if _, _, err := runCLI(t, "-C", dir, "eval", "export", "--out", expOut, "--min-fix-rounds", "1"); err != nil {
		t.Fatalf("eval export: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(expOut, "tasks-7", "instruction.md"))
	if err != nil {
		t.Fatalf("read instruction.md: %v", err)
	}
	text := string(raw)
	if !strings.Contains(text, "Real tracker title") || !strings.Contains(text, "Real tracker body") {
		t.Fatalf("expected tracker title/body in instruction.md:\n%s", text)
	}
	if strings.Contains(text, "RAW_STDERR_SHOULD_NOT_LEAK") || strings.Contains(text, "ghp_1234567890") {
		t.Fatalf("instruction.md leaked raw stderr note or secret:\n%s", text)
	}
}
