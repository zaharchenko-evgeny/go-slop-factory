package local_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const commitMain = `set -e
echo 'package main' > main.go
git add main.go
git commit -q -m 'add main'
remote() { git ls-remote origin "refs/heads/$FACTORY_BRANCH"; }
`

// labelDev makes dev push its branch and report with a label, so the task keeps its stage.
func (f *fixture) labelDev(command string) {
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": command}})
	dev := f.def.Workflow.Nodes["dev"]
	dev.Config = map[string]any{"output": "push-to-source"}
	dev.Outcomes = map[string]core.OutcomeSpec{"done": {Do: effects{{"label.set": "built"}}}}
	f.def.Workflow.Nodes["dev"] = dev
}

// runOnce runs dev and fails the test with the run's note unless it succeeded.
func (f *fixture) runOnce() {
	f.t.Helper()
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{Step: true}); err != nil {
		f.t.Fatal(err)
	}
	if runs := f.runs(); len(runs) != 1 || runs[0].State != core.RunStateSucceeded {
		f.t.Fatalf("runs = %+v, want one that succeeded", runs)
	}
}

func TestOutcomePushesTheBranchBeforeItApplies(t *testing.T) {
	f := newFixture(t, devScript)
	f.labelDev(commitMain + `factory outcome done --dry-run
[ -z "$(remote)" ] || { echo "a dry run pushed" >&2; exit 1; }
cd /
factory outcome done
cd "$FACTORY_WORKDIR"
[ "$(remote | cut -f1)" = "$(git rev-parse HEAD)" ] || { echo "not pushed when the outcome returned" >&2; exit 1; }
git commit -q --allow-empty -m 'after the outcome'`)
	f.runOnce()
	if got := f.appGit("log", "-1", "--format=%s", "factory/t-1-add-main"); got != "after the outcome" {
		t.Fatalf("the driver must push later commits, the branch ends with %q", got)
	}
}

func TestOutcomeChangesNothingWhenThePushFails(t *testing.T) {
	f := newFixture(t, devScript)
	hook := filepath.Join(f.vcsDir, "app.git", "hooks", "pre-receive")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho 'protected by test' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	task := filepath.Join(f.tasksDir, "T-1.md")
	f.labelDev(commitMain + `if factory outcome done 2> ../err; then echo "a rejected push must fail the outcome" >&2; exit 1; fi
grep -q 'outcome done was not applied' ../err && grep -q 'protected by test' ../err || { cat ../err >&2; exit 1; }
if grep -q built '` + task + `'; then echo "the label was set" >&2; exit 1; fi
rm '` + hook + `'
factory outcome done`)
	f.runOnce()
	if !trackerkit.HasLabel(f.task(), "built") {
		t.Fatal("the retried outcome did not apply")
	}
}

func TestOutcomeOfAReadOnlyNodeDoesNotPush(t *testing.T) {
	f := newFixture(t, devScript)
	f.labelDev(`factory outcome done`)
	dev := f.def.Workflow.Nodes["dev"]
	dev.Config = map[string]any{"output": "read-only"}
	f.def.Workflow.Nodes["dev"] = dev
	f.runOnce()
	if got := f.appGit("branch", "--list", "factory/*"); got != "" {
		t.Fatalf("branches = %q, want none", got)
	}
}

// Every repository the run changed gets its PR, although the outcome already pushed the branches.
func TestOutcomePushKeepsThePRsOfEveryRepo(t *testing.T) {
	f := newFixture(t, devScript)
	for _, name := range []string{"lib", "idle"} {
		bareRepo(t, f.vcsDir, name)
		env := f.def.Factory.Environments["main"]
		env.Repos = append(env.Repos, core.RepoSpec{Name: name, URL: strings.Replace(env.Repos[0].URL, "app", name, 1), Branch: "main", Write: true})
		f.def.Factory.Environments["main"] = env
	}
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "shell", Settings: map[string]any{"command": `set -e
for r in app lib; do (cd $r && echo x > x.txt && git add x.txt && git commit -q -m "change $r"); done
factory outcome done
# Another run refreshes the shared mirrors, so nothing looks unpushed any more.
for r in app lib; do git -C $r fetch -q origin '+refs/heads/*:refs/remotes/origin/*'; done`}})
	f.runOnce()
	adapter, err := vcs.NewAdapter(f.reg, "git", vcsProvider(f, "git"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"app": true, "lib": true, "idle": false} {
		pr, err := adapter.ReadPR(context.Background(), core.RepoSpec{Name: name, URL: strings.Replace(f.def.Factory.Environments["main"].Repos[0].URL, "app", name, 1)}, "factory/t-1-add-main")
		if err != nil || (pr != nil) != want {
			t.Errorf("PR in %s = %+v, %v, want %v", name, pr, err, want)
		}
	}
}
