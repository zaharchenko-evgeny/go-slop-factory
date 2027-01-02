package local_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// versions hands a daemon the version of the definition that the test wants it to run.
type versions struct {
	f    *fixture
	mu   sync.Mutex
	want core.Definition
	err  error
}

func (v *versions) set(def core.Definition, err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.want, v.err = def, err
}

// write makes a copy of the fixture's definition under a version name, as a host does before a start.
func (v *versions) write(name string, change func(fc *core.FactoryConfig, wf *core.WorkflowConfig)) core.Definition {
	v.f.t.Helper()
	dir := filepath.Join(v.f.root, "versions", name)
	home := v.f.sync().Dir
	if err := os.CopyFS(dir, os.DirFS(home)); err != nil {
		v.f.t.Fatal(err)
	}
	mark, _ := json.Marshal(core.DefinitionOrigin{Home: home, Version: name})
	if err := os.WriteFile(filepath.Join(dir, core.VersionFile), mark, 0o644); err != nil {
		v.f.t.Fatal(err)
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		v.f.t.Fatal(err)
	}
	if change != nil {
		change(&def.Factory, &def.Workflow)
		writeYAML(v.f.t, filepath.Join(dir, "factory.yaml"), def.Factory)
		writeYAML(v.f.t, filepath.Join(dir, "workflow.yaml"), def.Workflow)
		if def, err = core.LoadDefinition(dir); err != nil {
			v.f.t.Fatal(err)
		}
	}
	return def
}

func (v *versions) start(def core.Definition) {
	v.f.t.Helper()
	v.set(def, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- v.f.surf.Start(ctx, def, core.StartOpts{Foreground: true, Update: func(context.Context, core.Definition) (core.Definition, error) {
			v.mu.Lock()
			defer v.mu.Unlock()
			return v.want, v.err
		}})
	}()
	v.f.t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			v.f.t.Error(err)
		}
	})
	v.waitRunning(def.Version)
}

func (v *versions) state() statekit.VersionState {
	v.f.t.Helper()
	sd, err := statekit.NewStateDir(v.f.def.Factory.Name)
	if err != nil {
		v.f.t.Fatal(err)
	}
	st, err := sd.ReadVersion()
	if err != nil {
		v.f.t.Fatal(err)
	}
	return st
}

func (v *versions) waitRunning(name string) {
	v.f.t.Helper()
	waitFor(v.f.t, "the daemon did not change to "+name, func() bool { return v.state().Version == name })
}

func (v *versions) waitRefused(text string) {
	v.f.t.Helper()
	waitFor(v.f.t, "the daemon did not refuse the version: "+text, func() bool {
		r := v.state().Refused
		return r != nil && strings.Contains(r.Error, text)
	})
}

func (f *fixture) stage(id string) string {
	f.t.Helper()
	tr, err := f.reg.NewTracker("tasks", f.def.Factory.Trackers["tasks"])
	if err != nil {
		f.t.Fatal(err)
	}
	task, err := tr.ReadTask(context.Background(), core.TaskRef{Tracker: "tasks", ID: id})
	if err != nil {
		f.t.Fatal(err)
	}
	return task.Stage
}

// versionsOf lists "node version state" of the runs of a task, oldest first.
func (f *fixture) versionsOf(id string) []string {
	f.t.Helper()
	var out []string
	for _, r := range f.runs() {
		if r.TaskID == id {
			out = append(out, fmt.Sprint(r.Node, " ", r.Version, " ", r.State))
		}
	}
	slices.Reverse(out)
	return out
}

// gatedDev is an agent that works until the test creates the file it waits for.
func gatedDev(t *testing.T) (script string, release func()) {
	gate := filepath.Join(t.TempDir(), "go")
	return "until [ -e '" + gate + "' ]; do sleep 0.02; done\n" + devScript, func() {
		if err := os.WriteFile(gate, nil, 0o644); err != nil {
			t.Error(err)
		}
	}
}

// devEndsIn sends the outcome of the dev node to a new waiting stage.
func devEndsIn(stage string) func(*core.FactoryConfig, *core.WorkflowConfig) {
	return func(_ *core.FactoryConfig, wf *core.WorkflowConfig) {
		wf.Stages.Waiting[stage] = core.WaitingStageSpec{Wait: "false"}
		dev := wf.Nodes["dev"]
		dev.Outcomes = map[string]core.OutcomeSpec{"done": {Do: effects{{"stage.set": stage}}}}
		wf.Nodes["dev"] = dev
	}
}

func TestARunFinishesOnItsVersionAndTheNextStepUsesTheNewOne(t *testing.T) {
	script, release := gatedDev(t)
	f := newFixture(t, script)
	v := &versions{f: f}
	v1, v2 := v.write("v1", nil), v.write("v2", devEndsIn("in-check"))
	v.start(v1)
	waitFor(t, "the dev agent did not start", func() bool { return slices.Equal(f.versionsOf("T-1"), []string{"dev v1 running"}) })

	v.set(v2, nil)
	v.waitRunning("v2")
	f.writeTask("T-2", "Second", "in-dev")
	waitFor(t, "the new version started no agent while an old one runs", func() bool { return slices.Equal(f.versionsOf("T-2"), []string{"dev v2 running"}) })
	release()

	waitFor(t, "the task of the old run did not end", func() bool { return f.stage("T-1") == "done" })
	waitFor(t, "the task of the new run is not in the new stage", func() bool { return f.stage("T-2") == "in-check" })
	waitFor(t, "the runs did not end", func() bool { return !slices.ContainsFunc(f.runs(), runtimekit.RunRecord.Active) })
	if got := f.versionsOf("T-1"); !slices.Equal(got, []string{"dev v1 succeeded", "review v2 succeeded"}) {
		t.Fatalf("runs of T-1 = %q", got)
	}
}

// The second task waits for the only slot when the version changes, so the new version starts it, once.
func TestAQueuedRunStartsOnTheNewVersion(t *testing.T) {
	script, release := gatedDev(t)
	f := newFixture(t, script)
	f.writeTask("T-2", "Second", "in-dev")
	v := &versions{f: f}
	one := func(fc *core.FactoryConfig, _ *core.WorkflowConfig) { fc.Surfaces["local"].Config["max_parallel"] = 1 }
	v1 := v.write("v1", one)
	v2 := v.write("v2", func(fc *core.FactoryConfig, wf *core.WorkflowConfig) { one(fc, wf); devEndsIn("in-check")(fc, wf) })
	surf, err := f.reg.NewSurface("local", v1.Factory.Surfaces["local"])
	if err != nil {
		t.Fatal(err)
	}
	f.surf = surf
	v.start(v1)
	waitFor(t, "the first agent did not start", func() bool { return len(f.runs()) == 1 })
	first, second := f.runs()[0].TaskID, "T-2"
	if first == "T-2" {
		second = "T-1"
	}
	v.set(v2, nil)
	v.waitRunning("v2")
	release()
	waitFor(t, "the tasks did not end", func() bool { return f.stage(first) == "done" && f.stage(second) == "in-check" })
	if got := f.versionsOf(second); len(got) != 1 || !strings.HasPrefix(got[0], "dev v2") {
		t.Fatalf("runs of the queued task = %q", got)
	}
}

func TestAVersionThatRemovesAStageWaitsForItsTasks(t *testing.T) {
	f := newFixture(t, devScript)
	f.def.Workflow.Stages.Waiting["hold"] = core.WaitingStageSpec{Wait: "false"}
	f.writeTask("T-1", "Held", "hold")
	v := &versions{f: f}
	v1 := v.write("v1", nil)
	v2 := v.write("v2", func(_ *core.FactoryConfig, wf *core.WorkflowConfig) { delete(wf.Stages.Waiting, "hold") })
	v.start(v1)
	v.set(v2, nil)
	v.waitRefused("hold: tasks:T-1")
	if got := v.state().Version; got != "v1" {
		t.Fatalf("running version = %s", got)
	}
	st, err := f.surf.Status(context.Background(), v1)
	if err != nil || st.Version != "v1" || !strings.Contains(st.Detail, "hold: tasks:T-1") {
		t.Fatalf("status = %+v, %v", st, err)
	}
	f.writeTask("T-1", "Held", "in-dev")
	v.waitRunning("v2")
	if r := v.state().Refused; r != nil {
		t.Fatalf("refused = %+v after the change", r)
	}
	waitFor(t, "the task did not go on", func() bool { return f.stage("T-1") == "done" })
}

// The running agent's outcome leads to a stage that the new version lacks, where the task would stay.
func TestAVersionThatRemovesTheNextStageOfARunningAgentWaitsForIt(t *testing.T) {
	script, release := gatedDev(t)
	f := newFixture(t, script)
	v := &versions{f: f}
	v1 := v.write("v1", nil)
	v2 := v.write("v2", func(fc *core.FactoryConfig, wf *core.WorkflowConfig) {
		devEndsIn("in-check")(fc, wf)
		delete(wf.Stages.Waiting, "in-review")
		delete(wf.Nodes, "review")
		wf.Rules = nil
	})
	v.start(v1)
	waitFor(t, "the dev agent did not start", func() bool { return len(f.runs()) == 1 })
	v.set(v2, nil)
	v.waitRefused("in-review: tasks:T-1")
	release()
	v.waitRunning("v2")
	if got := f.stage("T-1"); got != "done" {
		t.Fatalf("stage = %q, want the task past the removed stage", got)
	}
}

func TestAVersionThatCannotRunLeavesTheOldOneRunning(t *testing.T) {
	f := newFixture(t, devScript)
	v := &versions{f: f}
	f.writeTask("T-1", "Later", "in-review")
	v1 := v.write("v1", nil)
	broken := v.write("broken", func(_ *core.FactoryConfig, wf *core.WorkflowConfig) {
		dev := wf.Nodes["dev"]
		dev.When = "task.nonsense("
		wf.Nodes["dev"] = dev
	})
	v.start(v1)
	v.set(core.Definition{}, errors.New("fetch main: no network"))
	v.waitRefused("no network")
	v.set(broken, nil)
	v.waitRefused("nonsense")
	f.writeTask("T-2", "Second", "in-dev")
	waitFor(t, "the old version stopped working", func() bool { return f.stage("T-2") == "done" })
	if got := f.versionsOf("T-2"); !slices.Equal(got, []string{"dev v1 succeeded", "review v1 succeeded"}) {
		t.Fatalf("runs = %q", got)
	}
	v.set(v1, nil) // a revert
	waitFor(t, "the error stayed after the revert", func() bool { return v.state().Refused == nil })
}

func TestTheNewVersionTakesOverTheWebhookPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	f := newFixture(t, devScript)
	f.writeTask("T-1", "Later", "in-review")
	v := &versions{f: f}
	hook := func(path string) func(fc *core.FactoryConfig, wf *core.WorkflowConfig) {
		return func(fc *core.FactoryConfig, _ *core.WorkflowConfig) {
			fc.Surfaces["local"].Config["extra"] = map[string]any{"listen_addr": addr}
			if fc.Config == nil {
				fc.Config = map[string]any{}
			}
			fc.Config["webhooks"] = map[string]any{"hook": map[string]any{"path": path, "auth": "none"}}
		}
	}
	v1, v2 := v.write("v1", hook("/one")), v.write("v2", hook("/two"))
	surf, err := f.reg.NewSurface("local", v1.Factory.Surfaces["local"])
	if err != nil {
		t.Fatal(err)
	}
	f.surf = surf
	status := func(path string) int {
		res, err := http.Post("http://"+addr+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			return 0
		}
		res.Body.Close()
		return res.StatusCode
	}
	v.start(v1)
	waitFor(t, "the webhook of v1 does not answer", func() bool { return status("/one")/100 == 2 })
	v.set(v2, nil)
	v.waitRunning("v2")
	waitFor(t, "the webhook of v2 does not answer", func() bool { return status("/two")/100 == 2 && status("/one") == http.StatusNotFound })
}
