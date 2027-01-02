package cli_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// Each command is its own process in real life, so every look goes on from the saved cursor.
func TestWatchGoesOnFromItsCursor(t *testing.T) {
	stateRoot := t.TempDir()
	t.Setenv("FACTORY_STATE", stateRoot)
	dir := filepath.Join(t.TempDir(), "demo")
	writeLocalDBFactory(t, dir, makeBareRepo(t))
	// The tracker closes a task on "done" and leaves it open on any other final stage.
	wf := filepath.Join(dir, "workflow.yaml")
	b, err := os.ReadFile(wf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wf, []byte(strings.Replace(string(b), "final: [done]", "final: [done, shipped]", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		out, errOut, err := execCLI(t, args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, errOut)
		}
		return out
	}
	look := func(args ...string) []ui.WatchEvent {
		t.Helper()
		out := run(append([]string{"--json", "watch", "--timeout", "1ms"}, args...)...)
		var events []ui.WatchEvent
		for line := range strings.Lines(out) {
			var e ui.WatchEvent
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatalf("not one event a line: %v\n%s", err, out)
			}
			events = append(events, e)
		}
		return events
	}
	kinds := func(events []ui.WatchEvent) string {
		var out []string
		for _, e := range events {
			s := e.Kind
			if e.Task != nil {
				s += " " + e.Task.Title + " [" + e.From + ">" + e.Task.Stage + "]"
			}
			out = append(out, s)
		}
		return strings.Join(out, "; ")
	}
	expect := func(want string, events []ui.WatchEvent) {
		t.Helper()
		if got := kinds(events); got != want {
			t.Fatalf("events %q, want %q", got, want)
		}
	}
	run("registry", "add", dir)
	run("-C", dir, "deploy")
	submit := func(title, stage string) string {
		t.Helper()
		var res struct {
			Created []struct {
				ID string `json:"id"`
			} `json:"created"`
		}
		out := run("-C", dir, "--json", "task", "submit", "--title", title, "--body", "b", "--stage", stage)
		if err := json.Unmarshal([]byte(out), &res); err != nil || len(res.Created) != 1 {
			t.Fatalf("submit: %v\n%s", err, out)
		}
		return res.Created[0].ID
	}

	asks := submit("Asks", "blocked")
	expect("factory_stopped; needs_person Asks [>blocked]", look())
	expect("", look())
	works := submit("Works", "in-dev")
	expect("", look("--attention"))
	expect("needs_person Asks [>blocked]", look("--attention", "--cursor", "second")[1:])
	run("-C", dir, "task", "stage", works, "blocked")
	events := look("--once")
	expect("needs_person Works [in-dev>blocked]", events)
	if w := events[0].Task.WaitingOn; len(w) != 1 || w[0].Who != ui.WaitPerson || w[0].How != ui.HowComment || !events[0].Task.NeedsReply {
		t.Fatalf("waiting on %+v", w)
	}
	run("-C", dir, "task", "stage", asks, "done")
	expect("task_finished Asks [blocked>done]", look())
	ships := submit("Ships", "in-dev")
	expect("task_added Ships [>in-dev]", look())
	run("-C", dir, "task", "stage", ships, "shipped")
	expect("task_finished Ships [in-dev>shipped]", look("--attention"))
	run("-C", dir, "task", "stage", ships, "done") // closes it
	expect("", look())
	if out := run("watch", "--timeout", "1ms", "--cursor", "text"); !strings.Contains(out, "needs_person local:"+works+" [blocked] Works | person how=comment") {
		t.Fatalf("text output:\n%s", out)
	}
	if show := run("-C", dir, "task", "show", works); !strings.Contains(show, "waiting on: person how=comment") {
		t.Fatalf("task show:\n%s", show)
	}
}

func TestWatchRefuses(t *testing.T) {
	stateRoot := t.TempDir()
	t.Setenv("FACTORY_STATE", stateRoot)
	for _, args := range [][]string{{"--cursor", "../x"}, {"--interval", "1ms"}, {"extra"}, {"--only", "nope"}} {
		_, _, err := execCLI(t, append([]string{"watch", "--timeout", "1ms"}, args...)...)
		var exit *cli.ExitError
		if !errors.As(err, &exit) || exit.Code != 2 {
			t.Errorf("%v: %v", args, err)
		}
	}
	lock, err := statekit.LockFile(filepath.Join(stateRoot, "watch-busy.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if _, _, err := execCLI(t, "watch", "--timeout", "1ms", "--cursor", "busy"); !errors.Is(err, statekit.ErrLocked) {
		t.Errorf("two watchers on one cursor: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "watch-bad.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := execCLI(t, "watch", "--timeout", "1ms", "--cursor", "bad"); err == nil || !strings.Contains(err.Error(), "watch-bad.json") {
		t.Errorf("broken cursor: %v", err)
	}
}
