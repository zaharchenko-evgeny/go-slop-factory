package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type fakeSbx struct {
	status   string
	lastUsed time.Time
}

// fakeSandboxes is an in-memory sbx: sandboxes by name, a clock, and agent runs that block until
// released.
type fakeSandboxes struct {
	mu      sync.Mutex
	clock   time.Time
	boxes   map[string]*fakeSbx
	creates int
	shell   func(target, script string) (string, error)
	gates   map[string]chan struct{}
}

func (f *fakeSandboxes) gate(name string) chan struct{} {
	if f.gates[name] == nil {
		f.gates[name] = make(chan struct{})
	}
	return f.gates[name]
}

func sbxNotFound(name string) error { return errors.New("sandbox " + name + " not found") }

func (f *fakeSandboxes) run(ctx context.Context, args ...string) (Result, error) {
	f.mu.Lock()
	switch args[0] {
	case "ls":
		defer f.mu.Unlock()
		if args[1] == "-q" {
			var names []string
			for n := range f.boxes {
				names = append(names, n)
			}
			return Result{Stdout: strings.Join(names, "\n")}, nil
		}
		var items []map[string]any
		for n, b := range f.boxes {
			items = append(items, map[string]any{"name": n, "status": b.status, "last_used_at": b.lastUsed})
		}
		raw, _ := json.Marshal(items)
		return Result{Stdout: string(raw)}, nil
	case "create":
		defer f.mu.Unlock()
		f.creates++
		for i, a := range args {
			if a == "--name" {
				f.boxes[args[i+1]] = &fakeSbx{status: "running", lastUsed: f.clock}
			}
		}
		return Result{}, nil
	case "stop":
		defer f.mu.Unlock()
		name := args[len(args)-1]
		b := f.boxes[name]
		if b == nil {
			return Result{}, sbxNotFound(name)
		}
		b.status, b.lastUsed = "stopped", f.clock
		return Result{}, nil
	case "rm":
		defer f.mu.Unlock()
		name := args[len(args)-1]
		if f.boxes[name] == nil {
			return Result{}, sbxNotFound(name)
		}
		delete(f.boxes, name)
		return Result{}, nil
	case "inspect":
		defer f.mu.Unlock()
		b := f.boxes[args[len(args)-1]]
		if b == nil {
			return Result{}, sbxNotFound(args[len(args)-1])
		}
		return Result{Stdout: `{"state":"` + b.status + `"}`}, nil
	case "exec":
		agent := args[1] == "-w"
		name, rest := args[1], args[2:]
		if agent {
			name, rest = args[3], args[4:]
		}
		b := f.boxes[name]
		if b == nil {
			f.mu.Unlock()
			return Result{}, sbxNotFound(name)
		}
		b.status = "running" // real sbx exec starts a stopped sandbox
		switch {
		case !agent && rest[0] == "true":
			f.mu.Unlock()
			return Result{}, nil
		case !agent:
			shell := f.shell
			f.mu.Unlock()
			if shell == nil {
				return Result{}, nil
			}
			out, err := shell(name, rest[len(rest)-1])
			return Result{Stdout: out}, err
		}
		gate := f.gate(name)
		f.mu.Unlock()
		if rest[0] == "sleep" {
			select {
			case <-gate:
			case <-ctx.Done():
				return Result{}, ctx.Err()
			}
		}
		return Result{}, nil
	}
	f.mu.Unlock()
	return Result{}, nil
}

func TestSandboxContainerKittest(t *testing.T) {
	kittest.RunContainer(t, func(t *testing.T, reuseTTL string) kittest.ContainerHarness {
		f := &fakeSandboxes{clock: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC), boxes: map[string]*fakeSbx{}, gates: map[string]chan struct{}{}}
		e, err := NewWithRunner("fx", Config{Template: "tmpl", Config: common.Config{Checkout: "container", Reuse: true, ReuseTTL: reuseTTL}}, f.run)
		if err != nil {
			t.Fatal(err)
		}
		e.now = func() time.Time {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.clock
		}
		return kittest.ContainerHarness{
			Executor: e,
			RunCmd:   func() runtimekit.AgentCmd { return runtimekit.AgentCmd{Binary: "true"} },
			LongCmd:  func() runtimekit.AgentCmd { return runtimekit.AgentCmd{Binary: "sleep"} },
			ReleaseLong: func(task string) {
				f.mu.Lock()
				defer f.mu.Unlock()
				select {
				case <-f.gate(e.taskSandboxName(task)):
				default:
					close(f.gate(e.taskSandboxName(task)))
				}
			},
			SetShell: func(fn func(string, string) (string, error)) {
				f.mu.Lock()
				f.shell = fn
				f.mu.Unlock()
			},
			TaskTarget: e.taskSandboxName,
			Exists: func(task string) bool {
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.boxes[e.taskSandboxName(task)] != nil
			},
			Creates: func() int {
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.creates
			},
			Age: func(d time.Duration) {
				f.mu.Lock()
				f.clock = f.clock.Add(d)
				f.mu.Unlock()
			},
			Image: "tmpl",
		}
	})
}
