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
	obsjsonl "github.com/zaharchenko-evgeny/go-slop-factory/plugins/observers/jsonl"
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
	var payload map[string][]string
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if strings.Join(payload["observers"], ",") != "jsonl,otel" {
		t.Fatalf("observers = %v", payload["observers"])
	}
	if strings.Join(payload["evaluators"], ",") != "harbor" {
		t.Fatalf("evaluators = %v", payload["evaluators"])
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
	var rep core.EvalReport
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
	var rep core.EvalReport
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
		if r.Type == obsjsonl.TypeEval && r.Eval != nil && r.Eval.Candidate == "pr-2" && r.Eval.Passed == 1 {
			foundEval = true
		}
	}
	if !foundEval {
		t.Fatalf("expected ObserveEval record in %s, got %+v", telPath, recs)
	}

	// Compare regression exits with code 1
	baseReport := filepath.Join(dir, "base.json")
	baseBytes, _ := json.Marshal(core.EvalReport{
		Evaluator: "harbor", Candidate: "main", Total: 2, Passed: 2, PassRate: 1.0,
		Tasks: []core.EvalTaskResult{{TaskID: "t1", Passed: true, Reward: 1}, {TaskID: "t2", Passed: true, Reward: 1}},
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
