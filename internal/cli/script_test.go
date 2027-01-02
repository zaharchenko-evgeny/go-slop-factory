package cli_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
)

// On a surface without an executor the script runs here. It sees the same environment as a run, and its
// failure is the outcome `failed`, which the process may catch.
func TestScriptRunsTheCommandOfANode(t *testing.T) {
	for name, tc := range map[string]struct {
		command, stage string
		code           int
	}{
		"works":  {`echo "$FACTORY_NODE $FACTORY_TASK $FACTORY_STAGE $FACTORY_SURFACE $GREETING" > "$FACTORY_DIR/seen"`, "check", 0},
		"breaks": {`echo broken >&2; exit 3`, "repair", 1},
	} {
		t.Run(name, func(t *testing.T) {
			for _, k := range []string{"FACTORY_RUN_ID", "FACTORY_NODE", "FACTORY_TASK", "FACTORY_STAGE", "FACTORY_DIR", "AIR_EVENT_KIND"} {
				t.Setenv(k, "")
			}
			t.Setenv("AIR_SESSION", "1")
			dir := writeTree(t, map[string]string{
				"tasks/T-1.md": "---\nid: T-1\ntitle: One\nstage: check\n---\n",
				"factory.yaml": `
name: scripts
surface: air
trackers: { tasks: { adapter: markdown, path: tasks } }
environments: { main: { tracker: tasks, repos: [{ name: app, url: https://github.com/acme/app.git }] } }
defaults: { harness: claude }
agents:
  sh: { harness: shell, env: { GREETING: { value: hi } } }
  dev: { harness: claude }
surfaces: { air: { type: air, heartbeat: "0 * * * *" } }
`,
				"workflow.yaml": `
stages: { final: [ready], working: { check: { node: check, timeout: 1h }, repair: { node: repair, timeout: 1h } } }
nodes:
  check: { agent: sh, on: [schedule.tick], when: 'task.stage == "check"', output: read-only, settings: { command: '` + tc.command + `' }, outcomes: { done: { do: [{ stage.set: ready }] }, failed: { do: [{ stage.set: repair }] } } }
  repair: { agent: dev, on: [schedule.tick], when: 'task.stage == "repair"', output: read-only, outcomes: { done: { do: [{ stage.set: check }] } } }
`})
			_, _, err := runCLI(t, "-C", dir, "script", "--node", "check", "--task", "T-1")
			var exit *cli.ExitError
			if got := 0; err != nil && errors.As(err, &exit) {
				got = exit.Code
				if got != tc.code {
					t.Fatalf("exit %d: %v", got, err)
				}
			} else if err != nil || tc.code != 0 {
				t.Fatalf("error %v, want exit code %d", err, tc.code)
			}
			task, _ := os.ReadFile(filepath.Join(dir, "tasks", "T-1.md"))
			if !strings.Contains(string(task), "stage: "+tc.stage) {
				t.Errorf("task:\n%s", task)
			}
			if seen, _ := os.ReadFile(filepath.Join(dir, "seen")); name == "works" && string(seen) != "check T-1 check air hi\n" {
				t.Errorf("the script saw %q", seen)
			}
			if _, _, err := runCLI(t, "-C", dir, "script", "--node", "repair", "--task", "T-1"); err == nil {
				t.Error("repair is no script")
			}
		})
	}
}
