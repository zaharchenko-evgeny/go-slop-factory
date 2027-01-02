package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// TestTraceShowsHowAStepCameToItsOutcome reads one finished run back: its steps, what it reported, and
// the trajectory another process gets. Secrets the agent printed stay out of all of them.
func TestTraceShowsHowAStepCameToItsOutcome(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	dir := writeLimitResetFactory(t)
	if _, errOut, err := execCLI(t, "-C", dir, "task", "submit", "Trace me", "--stage", "in-dev"); err != nil {
		t.Fatalf("submit: %v\n%s", err, errOut)
	}
	addFinishedTaskRun(t, "limit-reset", "run-1")
	sd, err := statekit.NewStateDir("limit-reset")
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(sd.LogsDir(), "run-1")
	if err := os.MkdirAll(record, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		runtimekit.RunPromptFile: "Implement T-1",
		"output.log": `{"type":"assistant","message":{"id":"a","role":"assistant","content":[{"type":"tool_use","id":"c","name":"Bash","input":{"command":"make test"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"leaked sk-abcdefghijklmnopqrstuv"}]}}
`,
	} {
		if err := os.WriteFile(filepath.Join(record, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtimekit.AppendRunReport(filepath.Join(record, runtimekit.RunReportsFile), runtimekit.RunReport{
		At: time.Now(), Kind: runtimekit.ReportOutcome, Name: "done", Note: "tests pass", Effects: []string{"stage.set review"}}); err != nil {
		t.Fatal(err)
	}

	short, errOut, err := execCLI(t, "-C", dir, "trace", "T-1")
	if err != nil {
		t.Fatalf("trace: %v\n%s", err, errOut)
	}
	for _, want := range []string{"1. implement (stage in-dev): succeeded, outcome done", "Bash x1", "outcome done: stage.set review", "tests pass", "definition abc123"} {
		if !strings.Contains(short, want) {
			t.Errorf("trace lacks %q:\n%s", want, short)
		}
	}
	if strings.Contains(short, "make test") {
		t.Errorf("trace prints steps without --steps:\n%s", short)
	}

	out := t.TempDir()
	if _, errOut, err := execCLI(t, "-C", dir, "trace", "--since", "1h", "--out", out); err != nil {
		t.Fatalf("trace --out: %v\n%s", err, errOut)
	}
	text, err := os.ReadFile(filepath.Join(out, "local-T-1", "trace.txt"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(out, "local-T-1", "01-implement.trajectory.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range []string{string(text), string(raw)} {
		if !strings.Contains(got, "make test") || strings.Contains(got, "sk-abc") {
			t.Errorf("want the steps without the secret:\n%s", got)
		}
	}
	var traj runtimekit.Trajectory
	if err := json.Unmarshal(raw, &traj); err != nil || traj.SchemaVersion != runtimekit.TrajectoryVersion || len(traj.Steps) != 2 || traj.Extra["outcome"] != "done" {
		t.Errorf("trajectory = %+v, %v", traj, err)
	}

	if _, _, err := execCLI(t, "-C", dir, "trace"); exitCode(err) != 2 {
		t.Errorf("trace without a selection: %v, want exit 2", err)
	}
}
