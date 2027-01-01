package air_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
)

// promptFlow is a definition with a markdown tracker deployed through the CLI to a fake Air, so a
// test runs the commands of the deployed prompts the way the Air agent does.
type promptFlow struct {
	t         *testing.T
	dir       string
	tasks     string
	fake      *fakeAirBlocks
	node      string // prompt of fx/implement@main
	reconcile string // prompt of fx/reconcile
}

func newPromptFlow(t *testing.T) *promptFlow {
	t.Helper()
	for _, k := range []string{"AIR_API_URL", "AIR_EVENT_KIND", "AIR_GATEWAY_INVOKE", "AIR_BACKEND_TOKEN", "AIR_AUTOMATIONS_TOKEN", "AIR_GATEWAY_TOKEN", "FACTORY_DIR", "FACTORY_RUN_ID", "FACTORY_TRACKER"} {
		t.Setenv(k, "")
	}
	t.Setenv("AIR_API_TOKEN", "tok")
	t.Setenv("FACTORY_STATE", t.TempDir())
	fake := newFake()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	f := &promptFlow{t: t, dir: t.TempDir(), fake: fake}
	f.tasks = filepath.Join(f.dir, "tasks")
	factoryYAML := `
name: fx
surface: air
trackers:
  md: { adapter: markdown, path: ` + f.tasks + ` }
models: { cheap: model-1 }
roles:
  dev: { prompt: roles/dev.md }
agents:
  dev: { role: dev, model: cheap, harness: claude }
environments:
  main:
    tracker: md
    repos:
      - { name: app, url: https://github.com/acme/app.git, branch: main, write: true }
surfaces:
  air: { type: air, project_id: p1, heartbeat: "*/30 * * * *", extra: { base_url: ` + srv.URL + `, token_cmd: none } }
`
	workflowYAML := `
stages:
  final: [done]
  working:
    in-dev: { node: implement, timeout: 30m }
  waiting:
    in-review: { wait: "true" }
nodes:
  implement:
    agent: dev
    on: [schedule.tick]
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done:
        do:
          - stage.set: done
`
	for name, body := range map[string]string{"factory.yaml": factoryYAML, "workflow.yaml": workflowYAML, "roles/dev.md": "# Dev\n"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(f.dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(f.tasks, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(nil, "-C", f.dir, "deploy"); err != nil {
		t.Fatalf("deploy: %v\n%s", err, out)
	}
	f.node, _ = fake.auto("fx/implement@main")["prompt"].(string)
	f.reconcile, _ = fake.auto("fx/reconcile")["prompt"].(string)
	if f.node == "" || f.reconcile == "" {
		t.Fatalf("deployed automations = %v", fake.autoNames())
	}
	// Air runs the agent in the checkout with the session marker and the env-config's FACTORY_ENV.
	t.Chdir(f.dir)
	t.Setenv("AIR_SESSION", "1")
	return f
}

// run runs the factory CLI with the deployed env-config's FACTORY_SURFACE/FACTORY_ENV plus the
// command's own FACTORY_* prefix, so no command inherits the previous task's binding.
func (f *promptFlow) run(vars map[string]string, args ...string) (string, error) {
	f.t.Helper()
	base := map[string]string{}
	if envCfg := f.fake.env("fx/main"); envCfg != nil {
		if list, ok := envCfg["variables"].([]any); ok {
			for _, raw := range list {
				if m, ok := raw.(obj); ok {
					k, _ := m["key"].(string)
					v, _ := m["value"].(string)
					if k == "FACTORY_SURFACE" || k == "FACTORY_ENV" || k == "FACTORY_DIR" {
						base[k] = v
					}
				}
			}
		}
	}
	for _, k := range []string{"FACTORY_SURFACE", "FACTORY_ENV", "FACTORY_DIR", "FACTORY_NODE", "FACTORY_TASK", "FACTORY_STAGE"} {
		val := base[k]
		if v, ok := vars[k]; ok {
			val = v
		}
		f.t.Setenv(k, val)
	}
	var out, errOut bytes.Buffer
	app, err := cli.NewApp(strings.NewReader(""), &out, &errOut)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := app.Run(context.Background(), args); err != nil {
		return out.String(), fmt.Errorf("factory %s: %w\n%s", strings.Join(args, " "), err, errOut.String())
	}
	return out.String(), nil
}

// command returns the backticked command of prompt that matches pattern, with its placeholders
// filled from fill, split into its FACTORY_* prefix and its factory arguments.
func (f *promptFlow) command(prompt, pattern string, fill map[string]string) (map[string]string, []string) {
	f.t.Helper()
	m := regexp.MustCompile("`([^`]*" + pattern + "[^`]*)`").FindStringSubmatch(prompt)
	if m == nil {
		f.t.Fatalf("prompt has no command matching %q:\n%s", pattern, prompt)
	}
	line := m[1]
	for k, v := range fill {
		line = strings.ReplaceAll(line, k, v)
	}
	vars := map[string]string{}
	fields := strings.Fields(line)
	for len(fields) > 0 && strings.HasPrefix(fields[0], "FACTORY_") {
		k, v, _ := strings.Cut(fields[0], "=")
		vars[k] = v
		fields = fields[1:]
	}
	if len(fields) == 0 || fields[0] != "factory" || strings.ContainsAny(line, "<>") {
		f.t.Fatalf("command %q is not a runnable factory command", line)
	}
	return vars, fields[1:]
}

func (f *promptFlow) writeTask(id, stage string) string {
	f.t.Helper()
	path := filepath.Join(f.tasks, id+".md")
	if err := os.WriteFile(path, []byte("---\nid: "+id+"\ntitle: Do it\nstage: "+stage+"\n---\n\nbody\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// begin runs the prompt's begin command for task and returns the launch stage it printed.
func (f *promptFlow) begin(task string) (string, error) {
	f.t.Helper()
	vars, args := f.command(f.node, "factory begin", map[string]string{"<id>": task})
	out, err := f.run(vars, args...)
	var rep struct {
		LaunchStage string `json:"launch_stage"`
	}
	if jerr := json.Unmarshal([]byte(out), &rep); jerr != nil {
		f.t.Fatalf("begin %s printed no JSON (%v): %v\n%s", task, err, jerr, out)
	}
	return rep.LaunchStage, err
}

// outcome runs the prompt's outcome command for task, bound to launchStage.
func (f *promptFlow) outcome(task, launchStage, outcome string) error {
	f.t.Helper()
	vars, args := f.command(f.node, "factory outcome", map[string]string{"<id>": task, "<launch_stage>": launchStage, "<outcome> [flags]": outcome})
	_, err := f.run(vars, args...)
	return err
}

func TestNodePromptBindsEachTaskOfAScheduledBatch(t *testing.T) {
	f := newPromptFlow(t)
	eligible := f.writeTask("T-1", "in-dev")
	ineligible := f.writeTask("T-2", "in-review")
	before := readFile(t, ineligible)

	vars, args := f.command(f.node, "tick --node implement", nil)
	if out, err := f.run(vars, args...); err != nil || !strings.Contains(out, "T-1") || strings.Contains(out, "T-2") {
		t.Fatalf("heartbeat listing = %v, want T-1 only:\n%s", err, out)
	}

	stage, err := f.begin("T-1")
	if err != nil || stage != "in-dev" {
		t.Fatalf("begin T-1 = %q, %v; want launch stage in-dev", stage, err)
	}
	var exit *cli.ExitError
	if _, err := f.begin("T-2"); !errors.As(err, &exit) || exit.Code != cli.ExitIneligible {
		t.Fatalf("begin T-2 = %v, want exit %d", err, cli.ExitIneligible)
	}
	if got := readFile(t, ineligible); got != before {
		t.Fatalf("an ineligible begin changed T-2:\n%s", got)
	}
	// T-1 reports with its own binding after T-2's begin ran in the same batch.
	if err := f.outcome("T-1", stage, "done"); err != nil {
		t.Fatalf("outcome T-1: %v", err)
	}
	if got := readFile(t, eligible); !strings.Contains(got, "stage: done") {
		t.Fatalf("T-1 did not move to done:\n%s", got)
	}
	if got := readFile(t, ineligible); got != before {
		t.Fatalf("T-1's outcome changed T-2:\n%s", got)
	}
}

func TestNodePromptOutcomeDropsAStaleLaunchStage(t *testing.T) {
	f := newPromptFlow(t)
	path := f.writeTask("T-1", "in-dev")
	stage, err := f.begin("T-1")
	if err != nil || stage != "in-dev" {
		t.Fatalf("begin = %q, %v; want launch stage in-dev", stage, err)
	}
	// A person moves the task while the agent works.
	f.writeTask("T-1", "in-review")
	var exit *cli.ExitError
	if err := f.outcome("T-1", stage, "done"); !errors.As(err, &exit) || exit.Code != cli.ExitIneligible {
		t.Fatalf("a stale outcome must tell the agent to stop with exit %d, got %v", cli.ExitIneligible, err)
	}
	if got := readFile(t, path); !strings.Contains(got, "stage: in-review") {
		t.Fatalf("a stale outcome moved the task:\n%s", got)
	}
}

func TestReconcilePromptTicksWithoutRoleOrOutcome(t *testing.T) {
	f := newPromptFlow(t)
	path := f.writeTask("T-1", "in-dev")
	before := readFile(t, path)
	vars, args := f.command(f.reconcile, "tick --all", nil)
	if len(vars) != 0 {
		t.Fatalf("reconcile command carries a run binding %v; it needs none", vars)
	}
	// Only the env-config's FACTORY_ENV is set, as on the reconcile automation.
	if out, err := f.run(map[string]string{"FACTORY_ENV": "main"}, args...); err != nil {
		t.Fatalf("reconcile tick: %v\n%s", err, out)
	}
	if got := readFile(t, path); got != before {
		t.Fatalf("reconcile changed a task it may only start on its node automation:\n%s", got)
	}
	if strings.Contains(f.reconcile, "factory outcome") || strings.Contains(f.reconcile, "roles/") {
		t.Fatalf("reconcile prompt asks for a role or an outcome:\n%s", f.reconcile)
	}
}

// Both kinds of automation run on the environment's env-config, where Air runs .air/cloud/startup.sh
// with FACTORY_ENV set.
func TestNodeAndReconcileAutomationsRunTheStartupScript(t *testing.T) {
	f := newPromptFlow(t)
	envCfg := f.fake.env("fx/main")
	vars, _ := json.Marshal(envCfg["variables"])
	if !strings.Contains(string(vars), `"key":"FACTORY_ENV","value":"main"`) {
		t.Fatalf("env-config variables = %s, want FACTORY_ENV=main for the startup script", vars)
	}
	for _, name := range []string{"fx/implement@main", "fx/reconcile"} {
		if got := f.fake.auto(name)["environmentConfigId"]; got == nil || got != envCfg["id"] {
			t.Errorf("%s environmentConfigId = %v, want the env-config %v", name, got, envCfg["id"])
		}
	}
}
