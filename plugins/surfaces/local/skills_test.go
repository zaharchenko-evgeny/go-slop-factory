package local_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// prompts returns every prompt any run of the fixture rendered.
func prompts(t *testing.T, f *fixture) []string {
	t.Helper()
	sd, err := statekit.NewStateDir(f.def.Factory.Name)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(sd.Root(), "runs", "*", "config", "prompt.md"))
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(files))
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

// promptSkills returns the skill name to SKILL.md path map of a prompt's skills section.
func promptSkills(prompt string) map[string]string {
	_, rest, ok := strings.Cut(prompt, "## Skills\n\n")
	if !ok {
		return nil
	}
	section, _, _ := strings.Cut(rest, "\n## ")
	out := map[string]string{}
	for _, line := range strings.Split(section, "\n") {
		name, path, ok := strings.Cut(strings.TrimPrefix(line, "- `"), "`: ")
		if ok && strings.HasPrefix(line, "- `") {
			out[name] = path
		}
	}
	return out
}

// A role run reads its skills where they are: the agent runs a file beside the skill's SKILL.md, the
// prompt names every skill by an absolute readable path, and the project checkout gains no skill
// files or links.
func TestRoleRunReadsSkillsInPlace(t *testing.T) {
	preflight := `set -e
for d in .claude/skills .pi/skills .codex/skills .junie/skills; do
	test ! -e "$d" || { echo "run wrote $d into the checkout" >&2; exit 1; }
done
test -z "$(git status --porcelain)" || { echo "run dirtied the checkout" >&2; exit 1; }
sh "$FACTORY_DIR/skills/gates/gates.sh" | grep -q gates-ran
`
	f := newFixture(t, preflight+devScript)
	skillDir := filepath.Join(f.def.Dir, "skills", "gates")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"SKILL.md": "# Gates\n\nRun `gates.sh` beside this file.\n", "gates.sh": "echo gates-ran\n"} {
		if err := os.WriteFile(filepath.Join(skillDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.setRuntime(func(d *runtimekit.Declared) {
		d.Skills = map[string]runtimekit.SkillSpec{"gates": {Path: "skills/gates"}}
		dev := d.Roles["dev"]
		dev.Skills = []string{"gates"}
		d.Roles["dev"] = dev
	})
	if _, err := f.surf.RunTask(context.Background(), f.sync(), f.ref(), core.RunOpts{}); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(f.def.Dir, "skills", "gates", "SKILL.md")
	found := false
	for _, p := range prompts(t, f) {
		got := promptSkills(p)
		if got["gates"] != want {
			continue
		}
		found = true
		for _, name := range []string{"gates", "factory-step", "factory-node"} {
			if !filepath.IsAbs(got[name]) {
				t.Fatalf("%s: %q is not an absolute path", name, got[name])
			}
			if _, err := os.Stat(got[name]); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
	if !found {
		t.Fatalf("no prompt named %s: %q", want, prompts(t, f))
	}
}
