package local_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// teamSetupFixture gives the fixture's team checkout the real setup.sh, an environment tool it
// installs and an in-place dev skill, and puts a hostile `factory` first on the host PATH. It
// returns the setup tool cache root and the decoy's call log.
func teamSetupFixture(t *testing.T, f *fixture) (toolRoot, decoyLog string) {
	t.Helper()
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	decoy := t.TempDir()
	decoyLog = filepath.Join(decoy, "called")
	writeFile(t, filepath.Join(decoy, "factory"), "#!/bin/sh\necho \"$@\" >> '"+decoyLog+"'\nexit 97\n", 0o755)
	t.Setenv("PATH", decoy+string(os.PathListSeparator)+os.Getenv("PATH"))

	setup, err := os.ReadFile(filepath.Join("..", "..", "..", "internal", "embedded", "assets", runtimekit.TeamSetupScript))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.def.Dir, runtimekit.TeamSetupScript), string(setup), 0o755)
	writeFile(t, filepath.Join(f.def.Dir, "teamtool.sh"), `printf '#!/bin/sh\necho team-tool\n' > "$FACTORY_TOOLS_BIN/teamtool"
chmod +x "$FACTORY_TOOLS_BIN/teamtool"
`, 0o644)
	writeFile(t, filepath.Join(f.def.Dir, "skills", "team-skill", "SKILL.md"), "# Team skill\n", 0o644)
	f.setRuntime(func(d *runtimekit.Declared) {
		d.Tools = map[string]runtimekit.ToolSpec{"teamtool": {Script: "teamtool.sh"}}
		d.Skills = map[string]runtimekit.SkillSpec{"team-skill": {Path: "skills/team-skill"}}
		dev := d.Roles["dev"]
		dev.Skills = []string{"team-skill"}
		d.Roles["dev"] = dev
	})
	env := f.def.Factory.Environments["main"]
	env.Tools = []string{"teamtool"}
	f.def.Factory.Environments["main"] = env
	return filepath.Join(cache, "factory", "tools"), decoyLog
}

func writeFile(t *testing.T, p, body string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), perm); err != nil {
		t.Fatal(err)
	}
}

// runChecks is the shell prologue every agent of the test runs in its project checkout: the trusted
// factory and the team setup's tool answer, and the checkout holds no Factory artifact.
func runChecks(toolRoot, decoyDir string) string {
	return fmt.Sprintf(`set -e
fail() { echo "$*" >&2; exit 1; }
case "$(command -v factory)" in %[2]q/*) fail "host factory won: $(command -v factory)" ;; esac
case "$(command -v teamtool)" in %[1]q/*) ;; *) fail "teamtool not from team setup: $(command -v teamtool)" ;; esac
test "$(teamtool)" = team-tool || fail "teamtool output"
test -z "$(git status --porcelain --ignored)" || fail "dirty checkout: $(git status --porcelain --ignored)"
test ! -e .factory || fail ".factory in checkout"
case "$FACTORY_SKILLS_DIR" in "$PWD"/*) fail "skills dir inside checkout" ;; esac
git config --local --list > %[3]q
`, toolRoot, decoyDir, filepath.Join(decoyDir, "config-$FACTORY_NODE"))
}

// Local worktree runs prepare from the team checkout: setup.sh runs once per run with the trusted
// engine ahead of a hostile host `factory`, its tool comes first on PATH, the dev prompt names the
// in-place skill and the generated node instructions, a roleless shell reviewer finds its node
// skill outside the checkout, both outcomes go through the real `factory outcome` CLI, and the
// project checkout gains no Factory artifact, skill copy or git config. Task work and a follow-up
// prepare the same way.
func TestWorktreeRunsPrepareFromTheTeamCheckout(t *testing.T) {
	f := newFixture(t, devScript)
	toolRoot, decoyLog := teamSetupFixture(t, f)
	decoyDir := filepath.Dir(decoyLog)
	checks := runChecks(toolRoot, decoyDir)
	skill := filepath.Join(f.def.Dir, "skills", "team-skill", "SKILL.md")

	dev := filepath.Join(t.TempDir(), "dev.sh")
	writeFile(t, dev, "#!/bin/sh\n"+checks+fmt.Sprintf(`prompt=$(cat)
for want in 'You are the developer.' 'Add main' %q '## Node `+"`dev`"+`' 'factory outcome done'; do
	printf '%%s' "$prompt" | grep -qF "$want" || fail "prompt lacks $want"
done
`, skill)+devScript+"\n", 0o755)
	f.setAgent("dev", runtimekit.AgentSpec{Role: "dev", Harness: "command", Settings: map[string]any{"binary": dev, "stdin": true}})
	f.setAgent("reviewer", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": checks + `
grep -rqF 'factory outcome approve' "$FACTORY_SKILLS_DIR" || fail "no generated review instructions"
` + reviewScript}})
	f.setAgent("probe", runtimekit.AgentSpec{Harness: "shell", Settings: map[string]any{"command": checks + "echo probe-ok"}})

	ctx := context.Background()
	if _, err := f.surf.RunTask(ctx, f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	if task := f.task(); task.Stage != "done" || !task.Closed {
		t.Fatalf("task = stage %q closed %v, want done", task.Stage, task.Closed)
	}
	// done moved the task to in-review and approve's review let merge-ready merge the PR.
	if pr := f.pr(); pr == nil || !pr.Merged {
		t.Fatalf("pr = %+v, want merged after the approve outcome", pr)
	}
	for _, r := range f.runs() {
		if r.State != core.RunStateSucceeded {
			t.Fatalf("run %+v", r)
		}
	}
	if got := f.appGit("ls-tree", "-r", "--name-only", "main"); got != "README.md\nfrom-ro.txt\nmain.go" {
		t.Fatalf("project tree on main:\n%s", got)
	}

	tws := f.surf.(runtimekit.TaskWorkSurface)
	fu, err := tws.FollowupTask(ctx, f.def, f.ref(), runtimekit.FollowupOpts{Agent: "probe", Prompt: "check the setup"})
	if err != nil || fu.State != core.RunStateSucceeded || !strings.Contains(fu.Stdout, "probe-ok") {
		t.Fatalf("followup = %+v, %v", fu, err)
	}
	ex, err := tws.ExecTask(ctx, f.def, f.ref(), runtimekit.ExecOpts{Command: []string{"sh", "-c", "command -v factory; command -v teamtool"}})
	if err != nil || ex.ExitCode != 0 {
		t.Fatalf("exec = %+v, %v", ex, err)
	}
	if lines := strings.Split(strings.TrimSpace(ex.Stdout), "\n"); len(lines) != 2 || strings.HasPrefix(lines[0], decoyDir) || !strings.HasPrefix(lines[1], toolRoot) {
		t.Fatalf("exec PATH answers %q, want the trusted factory and the team setup tool", lines)
	}

	if raw, err := os.ReadFile(decoyLog); err == nil {
		t.Fatalf("the host factory ran: %s", raw)
	}
	for _, node := range []string{"dev", "review"} {
		raw, err := os.ReadFile(filepath.Join(decoyDir, "config-"+node))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			if strings.Contains(strings.ToLower(line), "skill") || strings.HasPrefix(line, "include") || strings.HasPrefix(line, "core.hookspath") {
				t.Fatalf("%s checkout git config carries %q", node, line)
			}
		}
	}
}

// A failing team setup fails the run before its agent starts, and the run closes lost.
func TestWorktreeRunFailsBeforeAgentWhenTeamSetupFails(t *testing.T) {
	f := newFixture(t, "touch agent-ran; exit 1")
	writeFile(t, filepath.Join(f.def.Dir, runtimekit.TeamSetupScript), "echo 'engine digest mismatch' >&2\nexit 3\n", 0o755)
	_, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{})
	if err == nil || !strings.Contains(err.Error(), "team setup") || !strings.Contains(err.Error(), "engine digest mismatch") {
		t.Fatalf("want a team setup failure carrying its output, got %v", err)
	}
	if runs := f.runs(); len(runs) != 1 || runs[0].State != core.RunStateLost {
		t.Fatalf("runs = %+v, want one lost run", runs)
	}
}
