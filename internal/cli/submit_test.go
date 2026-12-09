package cli_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// countingEffects handles the test effect kinds: count always succeeds, flaky fails its first
// fails calls.
type countingEffects struct {
	mu    sync.Mutex
	fails int
	calls map[string]int
}

func (h *countingEffects) Name() string    { return "counting" }
func (h *countingEffects) Kinds() []string { return []string{"count", "flaky"} }
func (h *countingEffects) Apply(_ context.Context, eff core.Effect) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls[eff.Kind]++
	if eff.Kind == "flaky" && h.fails > 0 {
		h.fails--
		return errors.New("flaky effect failed")
	}
	return nil
}

func (h *countingEffects) count(kind string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[kind]
}

type countingPlugin struct{ h *countingEffects }

func (countingPlugin) Name() string { return "test-counting" }
func (p countingPlugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{Name: "test-counting", Effects: []core.EffectSpec{
		{Kind: "count", DefaultTarget: "task"}, {Kind: "flaky", DefaultTarget: "task"},
	}})
	r.RegisterEffectHandler("counting", func(string, map[string]any) (core.EffectHandler, error) { return p.h, nil })
	return nil
}

// submitFactory is a local factory whose implement outcomes run the counting effects.
type submitFactory struct {
	t     *testing.T
	dir   string
	tasks string
	h     *countingEffects
}

func newSubmitFactory(t *testing.T, fails int) *submitFactory {
	t.Helper()
	t.Setenv("FACTORY_STATE", t.TempDir())
	dir := t.TempDir()
	f := &submitFactory{t: t, dir: dir, tasks: filepath.Join(dir, "tasks"), h: &countingEffects{fails: fails, calls: map[string]int{}}}
	files := map[string]string{
		"factory.yaml": `
name: submit-factory
surface: local
trackers:
  md: { adapter: markdown, path: ` + f.tasks + ` }
roles:
  dev: { prompt: roles/dev.md }
agents:
  dev: { role: dev, harness: shell }
environments:
  main: { tracker: md }
effects:
  counting: { adapter: counting }
surfaces:
  local: { type: local, poll_interval: 50ms }
`,
		"workflow.yaml": `
stages:
  final: [done]
  working:
    in-dev: { node: implement, timeout: 30m }
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    output: read-only
    outcomes:
      done:
        do:
          - count: {}
          - flaky: {}
          - stage.set: done
      stop:
        do:
          - run.cancel: {}
          - stage.set: done
`,
		"roles/dev.md": "Do it.\n",
		"tasks/T-1.md": "---\nid: T-1\ntitle: Add feature\nstage: in-dev\n---\nBody\n",
	}
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *submitFactory) run(args ...string) (string, error) {
	f.t.Helper()
	var out, errBuf bytes.Buffer
	app, err := cli.NewApp(strings.NewReader(""), &out, &errBuf, countingPlugin{f.h})
	if err != nil {
		f.t.Fatal(err)
	}
	err = app.Run(context.Background(), append([]string{"-C", f.dir}, args...))
	return out.String() + errBuf.String(), err
}

func (f *submitFactory) stage() string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.tasks, "T-1.md"))
	if err != nil {
		f.t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "stage: "); ok {
			return v
		}
	}
	return ""
}

func (f *submitFactory) stateDir() *statekit.StateDir {
	f.t.Helper()
	sd, err := statekit.NewStateDir("submit-factory")
	if err != nil {
		f.t.Fatal(err)
	}
	return sd
}

// journal opens the factory's journal through a registry with the bundled plugins.
func (f *submitFactory) journal() interface {
	core.DeliveryJournal
	runtimekit.RunStore
} {
	f.t.Helper()
	app, err := cli.NewApp(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{})
	if err != nil {
		f.t.Fatal(err)
	}
	j, err := app.Reg.NewJournal("sqlite", core.JournalConfig{Path: f.stateDir().File(statekit.DefaultJournalFile)})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { j.Close() })
	return j.(interface {
		core.DeliveryJournal
		runtimekit.RunStore
	})
}

func (f *submitFactory) pending() []core.Delivery {
	f.t.Helper()
	p, err := f.journal().PendingEvents(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// daemonPass runs the local daemon until the task is done.
func (f *submitFactory) daemonPass() {
	f.t.Helper()
	app, err := cli.NewApp(strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, countingPlugin{f.h})
	if err != nil {
		f.t.Fatal(err)
	}
	def, err := core.LoadDefinition(f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	surf, err := app.Reg.NewSurface("local", def.Factory.Surfaces["local"])
	if err != nil {
		f.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- surf.Start(ctx, def, core.StartOpts{Foreground: true}) }()
	deadline := time.Now().Add(20 * time.Second)
	for f.stage() != "done" || len(f.pending()) != 0 {
		if time.Now().After(deadline) {
			cancel()
			<-errc
			f.t.Fatalf("daemon did not apply the pending outcome: stage %q, pending %+v", f.stage(), f.pending())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-errc; err != nil {
		f.t.Fatal(err)
	}
}

func TestOutcomeApplyIsDurableOnTheLocalSurface(t *testing.T) {
	f := newSubmitFactory(t, 1)
	out, err := f.run("outcome", "done", "--apply", "--env", "main", "--task", "T-1", "--node", "implement")
	if err == nil || !strings.Contains(err.Error(), "flaky effect failed") {
		t.Fatalf("first attempt: err = %v\n%s", err, out)
	}
	pending := f.pending()
	if len(pending) != 1 || pending[0].Event.Kind != core.EventRunFinished || pending[0].Run == nil || pending[0].Run.Outcome != "done" {
		t.Fatalf("the outcome's run.finished must stay pending in the journal, got %+v", pending)
	}
	if f.stage() != "in-dev" || f.h.count("count") != 1 {
		t.Fatalf("after the failure: stage %q, calls %v", f.stage(), f.h.calls)
	}

	f.daemonPass()
	if f.h.count("count") != 1 || f.h.count("flaky") != 2 {
		t.Fatalf("each effect must be applied once across the retry, calls = %v", f.h.calls)
	}
}

func TestOutcomeApplyRunsRunCancel(t *testing.T) {
	f := newSubmitFactory(t, 0)
	ctx := context.Background()
	if err := f.stateDir().Init(f.dir); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.journal().ClaimRun(ctx, runtimekit.RunRecord{RunID: "r1", Environment: "main", Tracker: "md", TaskID: "T-1", Node: "implement", State: core.RunStateRunning}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if out, err := f.run("outcome", "stop", "--apply", "--env", "main", "--task", "T-1", "--node", "implement"); err != nil {
		t.Fatalf("outcome with run.cancel: %v\n%s", err, out)
	}
	if got, err := f.journal().GetRun(ctx, "r1"); err != nil || got.State != core.RunStateCancelled {
		t.Fatalf("run.cancel must cancel the task's active run, got %+v, %v", got, err)
	}
	if f.stage() != "done" {
		t.Fatalf("stage = %q", f.stage())
	}
}

func TestOutcomeApplyQueuesWhileAnotherDriverHoldsTheTask(t *testing.T) {
	f := newSubmitFactory(t, 0)
	sd := f.stateDir()
	if err := sd.Init(f.dir); err != nil {
		t.Fatal(err)
	}
	lock, err := sd.AcquireTaskLock("md", "T-1")
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.run("outcome", "done", "--apply", "--env", "main", "--task", "T-1", "--node", "implement")
	if err != nil || !strings.Contains(out, "queued") {
		t.Fatalf("outcome while the task is locked: err %v\n%s", err, out)
	}
	if f.stage() != "in-dev" || f.h.count("count") != 0 || len(f.pending()) != 1 {
		t.Fatalf("a queued outcome applies nothing: stage %q, calls %v, pending %d", f.stage(), f.h.calls, len(f.pending()))
	}
	if out, err := f.run("--json", "tick", "--task", "T-1", "--env", "main", "--event", "stage.changed"); err != nil || !strings.Contains(out, `"queued": true`) {
		t.Fatalf("tick while the task is locked: err %v\n%s", err, out)
	}
	lock.Release()

	f.daemonPass()
	if f.h.count("count") != 1 || f.h.count("flaky") != 1 {
		t.Fatalf("the daemon must apply the queued outcome once, calls = %v", f.h.calls)
	}
}
