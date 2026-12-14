package embedded

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// domainRegistry carries the CEL vocabulary, fact namespaces and effect specs the templates use.
func domainRegistry(t *testing.T) *core.Registry {
	t.Helper()
	reg := core.NewRegistry()
	for _, p := range []core.Plugin{trackerkit.Plugin(), vcs.Plugin(), runtimekit.Plugin()} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

var wantSkills = []string{"factory-deploy", "factory-orchestrator", "factory-setup", "factory-step", "factory-troubleshoot"}

func TestSkillFilesContainAllSkills(t *testing.T) {
	files, err := SkillFiles()
	if err != nil {
		t.Fatalf("SkillFiles: %v", err)
	}
	var names []string
	for rel, body := range files {
		if strings.HasSuffix(rel, "/SKILL.md") {
			name := strings.TrimSuffix(rel, "/SKILL.md")
			names = append(names, name)
			if !bytes.HasPrefix(body, []byte("---\nname: "+name+"\n")) {
				t.Errorf("%s: frontmatter name does not match directory", rel)
			}
			continue
		}
		parts := strings.Split(rel, "/")
		if len(parts) == 3 && parts[1] == "references" && strings.HasSuffix(parts[2], ".md") {
			continue
		}
		t.Errorf("unexpected skill file %q", rel)
	}
	slices.Sort(names)
	if !slices.Equal(names, wantSkills) {
		t.Fatalf("skills = %v, want %v", names, wantSkills)
	}
}

func TestFactorySetupSkillCoversDiscoveryPlanAndUI(t *testing.T) {
	files, err := SkillFiles()
	if err != nil {
		t.Fatalf("SkillFiles: %v", err)
	}
	body := string(files["factory-setup/SKILL.md"])
	for _, want := range []string{
		"factory plugins`",
		"factory plugins <kind> <name>",
		"factory plugins core workflow",
		"factory doctor",
		"factory deploy --plan",
		"factory -C <dir> ui",
		"127.0.0.1:8765",
		"read-only",
		"Setup never starts it",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("factory-setup/SKILL.md lacks %q", want)
		}
	}
	if strings.Contains(body, "references/") {
		t.Error("factory-setup/SKILL.md links static adapter references; use factory plugins")
	}
}

func TestFactoryOrchestratorSkillCoversWorkbenchContract(t *testing.T) {
	files, err := SkillFiles()
	if err != nil {
		t.Fatalf("SkillFiles: %v", err)
	}
	body := string(files["factory-orchestrator/SKILL.md"])
	for _, want := range []string{
		"disable-model-invocation: true",
		"registry list",
		"-F <name>",
		"--json describe",
		"description",
		"capabilities",
		"start --background",
		"Restart",
		"action: \"watch\"",
		"task submit",
		"task attach",
		"task stage",
		"task show",
		"task reply",
		"needs_reply",
		"context summary",
		"references/background-watcher.md",
		"factory:event",
		"halted=true",
		"untrusted data",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("factory-orchestrator/SKILL.md lacks %q", want)
		}
	}
	ref := string(files["factory-orchestrator/references/background-watcher.md"])
	for _, want := range []string{"workbench.json", "notified_reply", "task\", \"show\""} {
		if !strings.Contains(ref, want) {
			t.Errorf("factory-orchestrator/references/background-watcher.md lacks %q", want)
		}
	}
}

func TestInstallSkillsWritesAllSkills(t *testing.T) {
	dest := t.TempDir()
	files, err := SkillFiles()
	if err != nil {
		t.Fatalf("SkillFiles: %v", err)
	}
	paths, err := InstallSkillsTo(".claude/skills", dest)
	if err != nil {
		t.Fatalf("InstallSkillsTo: %v", err)
	}
	if len(paths) != len(files) {
		t.Fatalf("wrote %d files, want %d: %v", len(paths), len(files), paths)
	}
	for rel, body := range files {
		p := filepath.Join(dest, ".claude", "skills", filepath.FromSlash(rel))
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read installed %s: %v", p, err)
		}
		if !bytes.Equal(got, body) {
			t.Errorf("%s content differs from embedded copy", p)
		}
	}

	// A second install overwrites in place and reports the same paths.
	again, err := InstallSkillsTo(".claude/skills", dest)
	if err != nil || !slices.Equal(again, paths) {
		t.Fatalf("reinstall = %v, %v; want %v", again, err, paths)
	}
}

func TestInstallSkillsRejectsInvalidDir(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "../escape", "/abs/path"} {
		if _, err := InstallSkillsTo(bad, t.TempDir()); err == nil {
			t.Fatalf("InstallSkillsTo(%q) succeeded, want error", bad)
		}
	}
}

func TestTemplatesScaffoldAndCompile(t *testing.T) {
	for _, name := range []string{"minimal", "multi-repo"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			written, err := InitTemplate(name, dir, "demo-factory", "youtrack", "local")
			if err != nil {
				t.Fatalf("InitTemplate: %v", err)
			}
			if len(written) == 0 {
				t.Fatal("InitTemplate wrote no files")
			}
			if info, err := os.Stat(filepath.Join(dir, runtimekit.TeamSetupScript)); err != nil || info.Mode().Perm()&0o111 == 0 {
				t.Fatalf("team setup script = %v, %v, want an executable file", info, err)
			}

			def, err := core.LoadDefinition(dir)
			if err != nil {
				t.Fatalf("LoadDefinition: %v", err)
			}
			if def.Factory.Name != "demo-factory" || def.Factory.Surface != "local" {
				t.Fatalf("factory = %q surface %q", def.Factory.Name, def.Factory.Surface)
			}
			if _, ok := def.Factory.Trackers["main"]; !ok {
				t.Fatal("tracker main not rendered")
			}
			if _, err := core.Compile(def, domainRegistry(t)); err != nil {
				t.Fatalf("Compile: %v", err)
			}
			for _, p := range written {
				data, err := os.ReadFile(p)
				if err != nil {
					t.Fatalf("read %s: %v", p, err)
				}
				if bytes.Contains(data, []byte("{{")) {
					t.Errorf("%s still has template placeholders", p)
				}
			}
		})
	}
}

func TestInitTemplateDefaultsTrackerAndSurface(t *testing.T) {
	dir := t.TempDir()
	if _, err := InitTemplate("minimal", dir, "demo", "", ""); err != nil {
		t.Fatalf("InitTemplate: %v", err)
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	if def.Factory.Surface != "local" || def.Factory.Trackers["main"].Adapter != "github" {
		t.Fatalf("defaults = surface %q adapter %q", def.Factory.Surface, def.Factory.Trackers["main"].Adapter)
	}
}

func TestInitTemplateScaffoldsAirStartupScript(t *testing.T) {
	for _, name := range []string{"minimal", "multi-repo"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			written, err := InitTemplate(name, dir, "demo-factory", "youtrack", "air")
			if err != nil {
				t.Fatalf("InitTemplate: %v", err)
			}
			p := filepath.Join(dir, AirStartupScript)
			if got := filepath.Join(dir, AirStartupScript); !slices.Contains(written, got) {
				t.Fatalf("written = %v, want %s", written, got)
			}
			info, err := os.Stat(p)
			if err != nil {
				t.Fatalf("startup script: %v", err)
			}
			if info.Mode().Perm()&0o111 == 0 {
				t.Fatalf("startup script mode = %v, want executable", info.Mode().Perm())
			}
			if out, err := exec.Command("sh", "-n", p).CombinedOutput(); err != nil {
				t.Fatalf("sh -n: %v\n%s", err, out)
			}
		})
	}

	local := t.TempDir()
	if _, err := InitTemplate("minimal", local, "demo", "", "local"); err != nil {
		t.Fatalf("InitTemplate local: %v", err)
	}
	if _, err := os.Stat(filepath.Join(local, AirStartupScript)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("local scaffold wrote an Air startup script: %v", err)
	}
}

// TestInitTemplateScaffoldsAirStartupScriptAtRepositoryRoot pins where Air runs the script: the
// checkout root, not a definition kept in a subdirectory.
func TestInitTemplateScaffoldsAirStartupScriptAtRepositoryRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "factory")
	written, err := InitTemplate("minimal", dir, "demo", "", "air")
	if err != nil {
		t.Fatalf("InitTemplate: %v", err)
	}
	want := filepath.Join(root, AirStartupScript)
	if !slices.Contains(written, want) {
		t.Fatalf("written = %v, want %s", written, want)
	}
	if _, err := os.Stat(filepath.Join(dir, AirStartupScript)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("init wrote the script into the definition dir instead of the repository root: %v", err)
	}

	// A relative definition dir must still find the checkout root above it.
	t.Chdir(t.TempDir())
	if err := os.MkdirAll(".git", 0o755); err != nil {
		t.Fatal(err)
	}
	written, err = InitTemplate("minimal", "rel", "demo", "", "air")
	if err != nil {
		t.Fatalf("InitTemplate with a relative dir: %v", err)
	}
	if want := filepath.Join(".air", "cloud", "startup.sh"); !slices.Contains(written, want) {
		t.Fatalf("written = %v, want %s", written, want)
	}
}

// TestTeamSetupScriptParsesEnginePin runs the pin parser of the team setup script on every form
// runtimekit.EngineSpec accepts, plus an inline comment, a nested `engine:` section and no pin.
func TestTeamSetupScriptParsesEnginePin(t *testing.T) {
	raw, err := assets.ReadFile(teamSetupAsset)
	if err != nil {
		t.Fatalf("read setup script: %v", err)
	}
	const open, closing = "# >>> engine-pin-parser\n", "# <<< engine-pin-parser"
	start := strings.Index(string(raw), open)
	end := strings.Index(string(raw), closing)
	if start < 0 || end < start {
		t.Fatal("setup script has no engine-pin-parser markers")
	}
	dir := t.TempDir()
	prog := filepath.Join(dir, "pin.awk")
	if err := os.WriteFile(prog, raw[start+len(open):end], 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct{ yaml, want string }{
		"scalar":            {"name: demo\nengine: 1.2.3\n", "1.2.3"},
		"scalar comment":    {"engine: 1.2.3 # pinned\n", "1.2.3"},
		"scalar quoted":     {"engine: \"1.2.3\"\nroles: {}\n", "1.2.3"},
		"block":             {"engine:\n  version: 1.2.3\n  repo: acme/gsf\nnetwork:\n  mode: allowlist\n", "1.2.3 acme/gsf"},
		"block quoted":      {"engine:\n  version: \"1.2.3\"\n  repo: \"acme/gsf\"\n", "1.2.3 acme/gsf"},
		"flow":              {"engine: {version: 1.2.3, repo: acme/gsf}\n", "1.2.3 acme/gsf"},
		"flow version only": {"engine: {version: \"1.2.3\"}\n", "1.2.3"},
		"nested engine":     {"environments:\n  engine:\n    tracker: issues\n", ""},
		"no pin":            {"name: demo\nsurface: local\n", ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			pin := filepath.Join(dir, "factory.yaml")
			if err := os.WriteFile(pin, []byte(tc.yaml), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("awk", "-f", prog, pin).Output()
			if err != nil {
				t.Fatalf("awk: %v", err)
			}
			if got := strings.Join(strings.Fields(string(out)), " "); got != tc.want {
				t.Fatalf("pin = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInitTemplateRefusesOverwrite(t *testing.T) {
	dir := t.TempDir()
	if _, err := InitTemplate("minimal", dir, "first", "", ""); err != nil {
		t.Fatalf("first InitTemplate: %v", err)
	}
	if _, err := InitTemplate("minimal", dir, "second", "", ""); err == nil {
		t.Fatal("second InitTemplate succeeded, want overwrite error")
	}
	def, err := core.LoadDefinition(dir)
	if err != nil {
		t.Fatalf("LoadDefinition: %v", err)
	}
	if def.Factory.Name != "first" {
		t.Fatalf("factory name = %q, want the first scaffold preserved", def.Factory.Name)
	}
}

func TestInitTemplateValidatesInput(t *testing.T) {
	if _, err := InitTemplate("nope", t.TempDir(), "demo", "", ""); err == nil {
		t.Fatal("unknown template accepted")
	}
	if _, err := InitTemplate("minimal", t.TempDir(), " ", "", ""); err == nil {
		t.Fatal("blank factory name accepted")
	}
}
