package docker

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type fakeCtr struct {
	running  bool
	finished time.Time
}

// fakeDocker is an in-memory docker daemon: containers by name, a clock, and agent runs that
// block until released.
type fakeDocker struct {
	mu      sync.Mutex
	clock   time.Time
	ctrs    map[string]*fakeCtr
	creates int
	shell   func(target, script string) (string, error)
	gates   map[string]chan struct{}
}

func (f *fakeDocker) gate(name string) chan struct{} {
	if f.gates[name] == nil {
		f.gates[name] = make(chan struct{})
	}
	return f.gates[name]
}

func noSuchContainer(name string) error { return errors.New("Error: No such container: " + name) }

func (f *fakeDocker) run(ctx context.Context, args ...string) (Result, error) {
	f.mu.Lock()
	switch args[0] {
	case "ps":
		defer f.mu.Unlock()
		joined := strings.Join(args, " ")
		var names []string
		for name, c := range f.ctrs {
			switch {
			case strings.Contains(joined, "name=^/"+name+"$"):
				if c.running {
					return Result{Stdout: "running"}, nil
				}
				return Result{Stdout: "exited"}, nil
			case strings.Contains(joined, "status=exited") && !c.running:
				names = append(names, name)
			}
		}
		if strings.Contains(joined, "name=^/") {
			return Result{}, nil
		}
		return Result{Stdout: strings.Join(names, "\n")}, nil
	case "run":
		defer f.mu.Unlock()
		f.creates++
		for i, a := range args {
			if a == "--name" {
				f.ctrs[args[i+1]] = &fakeCtr{running: true}
			}
		}
		return Result{Stdout: "cid"}, nil
	case "start":
		defer f.mu.Unlock()
		c := f.ctrs[args[1]]
		if c == nil {
			return Result{}, noSuchContainer(args[1])
		}
		c.running = true
		return Result{}, nil
	case "stop":
		defer f.mu.Unlock()
		name := args[len(args)-1]
		c := f.ctrs[name]
		if c == nil {
			return Result{}, noSuchContainer(name)
		}
		c.running, c.finished = false, f.clock
		return Result{}, nil
	case "rm":
		defer f.mu.Unlock()
		name := args[len(args)-1]
		c := f.ctrs[name]
		switch {
		case c == nil:
			return Result{}, noSuchContainer(name)
		case c.running && args[1] != "-f":
			return Result{}, errors.New("cannot remove container " + name + ": container is running")
		}
		delete(f.ctrs, name)
		return Result{}, nil
	case "inspect":
		defer f.mu.Unlock()
		var lines []string
		var missing error
		for _, name := range args[3:] {
			if c := f.ctrs[name]; c != nil {
				lines = append(lines, "/"+name+" "+c.finished.Format(time.RFC3339Nano))
			} else {
				missing = noSuchContainer(name)
			}
		}
		return Result{Stdout: strings.Join(lines, "\n")}, missing
	case "exec":
		var name string
		var rest []string
		for i, a := range args {
			if strings.HasPrefix(a, "factory-") {
				name, rest = a, args[i+1:]
				break
			}
		}
		if f.ctrs[name] == nil {
			f.mu.Unlock()
			return Result{}, noSuchContainer(name)
		}
		if len(rest) >= 3 && rest[0] == "sh" && rest[1] == "-c" {
			shell := f.shell
			f.mu.Unlock()
			if shell == nil {
				return Result{}, nil
			}
			out, err := shell(name, rest[2])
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

func TestDockerContainerKittest(t *testing.T) {
	kittest.RunContainer(t, func(t *testing.T, reuseTTL string) kittest.ContainerHarness {
		f := &fakeDocker{clock: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC), ctrs: map[string]*fakeCtr{}, gates: map[string]chan struct{}{}}
		e, err := NewWithRunner("fx", Config{Image: "img", Config: common.Config{Checkout: "container", Reuse: true, ReuseTTL: reuseTTL}}, f.run)
		if err != nil {
			t.Fatal(err)
		}
		now := func() time.Time {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.clock
		}
		e.now = now
		return kittest.ContainerHarness{
			Executor: e,
			RunCmd:   func() runtimekit.AgentCmd { return runtimekit.AgentCmd{Binary: "true"} },
			LongCmd:  func() runtimekit.AgentCmd { return runtimekit.AgentCmd{Binary: "sleep"} },
			ReleaseLong: func(task string) {
				f.mu.Lock()
				defer f.mu.Unlock()
				select {
				case <-f.gate(e.taskContainerName(task)):
				default:
					close(f.gate(e.taskContainerName(task)))
				}
			},
			SetShell: func(fn func(string, string) (string, error)) {
				f.mu.Lock()
				f.shell = fn
				f.mu.Unlock()
			},
			TaskTarget: e.taskContainerName,
			Exists: func(task string) bool {
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.ctrs[e.taskContainerName(task)] != nil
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
			Image: "img",
		}
	})
}
