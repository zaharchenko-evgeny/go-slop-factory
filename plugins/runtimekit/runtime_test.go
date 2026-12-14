package runtimekit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newDef(t *testing.T) core.Definition {
	dir := t.TempDir()
	return core.Definition{Dir: dir, Factory: Set(core.FactoryConfig{}, Declared{Roles: map[string]RoleSpec{"dev": {}}})}
}

func TestRenderRolePromptIncludeAndCycle(t *testing.T) {
	def := newDef(t)
	write(t, def.Dir, "roles/dev/role.md", `Hi {{.name}}.{{include "shared/a.md"}} {{join ", " .items}} {{default "x" .missing}}`)
	write(t, def.Dir, "shared/a.md", `[A {{.name}}{{include "shared/b.md"}}]`)
	write(t, def.Dir, "shared/b.md", `[B]`)
	got, err := RenderRolePrompt(def, "dev", map[string]any{"name": "Bob", "items": []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Hi Bob.[A Bob[B]] a, b x"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}

	write(t, def.Dir, "shared/b.md", `{{include "shared/a.md"}}`)
	if _, err := RenderRolePrompt(def, "dev", map[string]any{"name": "Bob"}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("want cycle error, got %v", err)
	}

	write(t, def.Dir, "roles/dev/role.md", `{{include "../../etc/passwd"}}`)
	if _, err := RenderRolePrompt(def, "dev", nil); err == nil {
		t.Fatal("want escape error")
	}
}

func TestCheckPromptBudgets(t *testing.T) {
	def := newDef(t)
	def.Workflow.Settings.Limits.PromptLines = map[string]int{"role": 2, "agents_md": 1, "lessons": 3}
	write(t, def.Dir, "roles/dev/role.md", "a\nb\n")
	write(t, def.Dir, "roles/big/role.md", "a\nb\nc\n")
	write(t, def.Dir, "AGENTS.md", "a\nb\n")
	write(t, def.Dir, "lessons/x.md", "a\n")
	errs := CheckPromptBudgets(def)
	if len(errs) != 2 {
		t.Fatalf("want 2 errors, got %v", errs)
	}
	if !strings.Contains(errs[0].Error(), "roles/big/role.md") || !strings.Contains(errs[1].Error(), "AGENTS.md") {
		t.Fatalf("unexpected errors %v", errs)
	}
}

func TestMaterializeSkills(t *testing.T) {
	def := newDef(t)
	write(t, def.Dir, "skills/s1/SKILL.md", "one")
	write(t, def.Dir, "skills/s1/sub/x.txt", "x")
	sum, err := HashPath(filepath.Join(def.Dir, "skills/s1"))
	if err != nil {
		t.Fatal(err)
	}
	def.Factory = Set(def.Factory, Declared{
		Skills:   map[string]SkillSpec{"s1": {Path: "skills/s1", SHA256: sum}},
		Defaults: DefaultsConfig{Skills: []string{"s1"}},
		Roles:    map[string]RoleSpec{"dev": {Skills: []string{"s1"}}},
	})
	dest := filepath.Join(t.TempDir(), "out")
	if _, err := MaterializeSkills(def, "dev", "", dest, map[string][]byte{"emb/SKILL.md": []byte("emb")}); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{"s1/SKILL.md": "one", "s1/sub/x.txt": "x", "emb/SKILL.md": "emb"} {
		b, err := os.ReadFile(filepath.Join(dest, rel))
		if err != nil || string(b) != want {
			t.Fatalf("%s: %q %v", rel, b, err)
		}
	}
	if errs := VerifySkillChecksums(def); len(errs) != 0 {
		t.Fatal(errs)
	}

	write(t, def.Dir, "skills/s1/SKILL.md", "tampered")
	if _, err := MaterializeSkills(def, "dev", "", dest, nil); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("want mismatch, got %v", err)
	}
	if errs := VerifySkillChecksums(def); len(errs) != 1 {
		t.Fatalf("want 1 error, got %v", errs)
	}
}

func TestResolveSkillsReadsInPlace(t *testing.T) {
	def := newDef(t)
	write(t, def.Dir, "skills/gates/SKILL.md", "gates")
	write(t, def.Dir, "skills/gates/gates.sh", "#!/bin/sh\n")
	sum, err := HashPath(filepath.Join(def.Dir, "skills/gates"))
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(t.TempDir(), "skills-cache")
	write(t, cache, "ext/SKILL.md", "external")
	embeddedFS := map[string][]byte{"factory-step/SKILL.md": []byte("step")}
	runSkills := filepath.Join(t.TempDir(), "run-skills")
	if err := WriteEmbeddedSkills(runSkills, embeddedFS); err != nil {
		t.Fatal(err)
	}
	def.Factory = Set(def.Factory, Declared{
		Skills: map[string]SkillSpec{
			"gates": {Path: "skills/gates", SHA256: sum},
			"ext":   {Source: "github.com/example/skills"},
		},
		Roles: map[string]RoleSpec{"dev": {Skills: []string{"gates", "ext"}}},
	})
	got, err := ResolveSkills(def, "dev", cache, runSkills, embeddedFS)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.Abs(def.Dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []SkillPath{
		{Name: "factory-step", Path: filepath.Join(runSkills, "factory-step", "SKILL.md")},
		{Name: "gates", Path: filepath.Join(dir, "skills", "gates", "SKILL.md")},
		{Name: "ext", Path: filepath.Join(cache, "ext", "SKILL.md")},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("skills = %v, want %v", got, want)
	}
	for _, s := range got {
		if !filepath.IsAbs(s.Path) {
			t.Errorf("%s: %q is not absolute", s.Name, s.Path)
		}
		if _, err := os.Stat(s.Path); err != nil {
			t.Errorf("%s: %v", s.Name, err)
		}
	}
	// A relative reference inside a definition skill keeps working: the skill is read where it is.
	if _, err := os.Stat(filepath.Join(filepath.Dir(got[1].Path), "gates.sh")); err != nil {
		t.Fatalf("sibling file: %v", err)
	}
	// A roleless node gets the embedded guidance and no role error.
	if bare, err := ResolveSkills(def, "", cache, runSkills, embeddedFS); err != nil || len(bare) != 1 || bare[0].Name != "factory-step" {
		t.Fatalf("roleless skills = %v, %v", bare, err)
	}
	if _, err := ResolveSkills(def, "nope", cache, runSkills, embeddedFS); err == nil || !strings.Contains(err.Error(), `unknown role "nope"`) {
		t.Fatalf("want unknown role, got %v", err)
	}

	write(t, def.Dir, "skills/gates/SKILL.md", "tampered")
	if _, err := ResolveSkills(def, "dev", cache, runSkills, embeddedFS); err == nil || !strings.Contains(err.Error(), `skill "gates"`) {
		t.Fatalf("want gates mismatch, got %v", err)
	}
	if err := os.RemoveAll(filepath.Join(cache, "ext")); err != nil {
		t.Fatal(err)
	}
	write(t, def.Dir, "skills/gates/SKILL.md", "gates")
	if _, err := ResolveSkills(def, "dev", cache, runSkills, embeddedFS); err == nil || !strings.Contains(err.Error(), `skill "ext"`) {
		t.Fatalf("want missing cache entry, got %v", err)
	}
}

func TestEmbeddedSkillFiles(t *testing.T) {
	files, err := EmbeddedSkillFiles()
	if err != nil {
		t.Fatalf("EmbeddedSkillFiles: %v", err)
	}
	wantSkills := []string{"factory-deploy", "factory-orchestrator", "factory-setup", "factory-step", "factory-troubleshoot"}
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

func TestNodeEmbeddedSkillFiles(t *testing.T) {
	files, err := NodeEmbeddedSkillFiles()
	if err != nil {
		t.Fatalf("NodeEmbeddedSkillFiles: %v", err)
	}
	if len(files) != 1 || len(files["factory-step/SKILL.md"]) == 0 {
		t.Fatalf("got keys %v, want only factory-step/SKILL.md", files)
	}
	dest := filepath.Join(t.TempDir(), "skills")
	if err := WriteEmbeddedSkills(dest, files); err != nil {
		t.Fatalf("WriteEmbeddedSkills: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "factory-step", "SKILL.md"))
	if err != nil || !bytes.Equal(got, files["factory-step/SKILL.md"]) {
		t.Fatalf("written factory-step/SKILL.md mismatch: %v", err)
	}
}

func TestMCPResolveAndWrite(t *testing.T) {
	def := newDef(t)
	rk := Config(def)
	rk.MCPs = map[string]MCPSpec{
		"gh":  {Local: &LocalMCPBinding{URL: "https://${HOST}/mcp", Headers: map[string]string{"Authorization": "Bearer ${TOKEN}"}}},
		"fs":  {Local: &LocalMCPBinding{Command: "npx", Args: []string{"srv", "${ROOT}"}, Env: []string{"TOKEN"}}},
		"air": {Bindings: map[string]any{"air": map[string]any{"connector": "c"}}},
	}
	rk.Defaults.MCPs = []string{"gh", "air"}
	rk.Roles["dev"] = RoleSpec{MCPs: []string{"fs", "gh"}}
	def.Factory = Set(def.Factory, rk)
	vars := map[string]string{"HOST": "h.io", "TOKEN": "tok", "ROOT": "/r"}
	got, err := ResolveLocalMCPs(def, "dev", func(k string) string { return vars[k] })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["gh"].URL != "https://h.io/mcp" || got["gh"].Headers["Authorization"] != "Bearer tok" ||
		got["fs"].Args[1] != "/r" || got["fs"].Env[0] != "TOKEN=tok" {
		t.Fatalf("unexpected %+v", got)
	}
	for format, wantType := range map[string]any{MCPFormatStandard: nil, MCPFormatTyped: "stdio"} {
		p, err := WriteHarnessMCPConfig(format, got, filepath.Join(t.TempDir(), format))
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			MCPServers map[string]map[string]any `json:"mcpServers"`
		}
		b, _ := os.ReadFile(p)
		if err := json.Unmarshal(b, &cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.MCPServers["fs"]["command"] != "npx" || cfg.MCPServers["gh"]["url"] != "https://h.io/mcp" ||
			cfg.MCPServers["fs"]["type"] != wantType {
			t.Fatalf("%s: %s", format, b)
		}
		if format == MCPFormatTyped && cfg.MCPServers["gh"]["type"] != "http" {
			t.Fatalf("%s: %s", format, b)
		}
	}
	if _, err := WriteHarnessMCPConfig("claude", got, t.TempDir()); err == nil {
		t.Fatal("want unsupported format error")
	}
	rk.Roles["dev"] = RoleSpec{MCPs: []string{"missing"}}
	def.Factory = Set(def.Factory, rk)
	if _, err := ResolveLocalMCPs(def, "dev", nil); err == nil {
		t.Fatal("want undefined mcp error")
	}
}

func TestEnsureToolsPerToolDirs(t *testing.T) {
	def := newDef(t)
	platform := goruntime.GOOS + "/" + goruntime.GOARCH
	sums := func(b []byte) map[string]string {
		s := sha256.Sum256(b)
		return map[string]string{platform: hex.EncodeToString(s[:])}
	}
	payloadA := []byte("#!/bin/sh\necho a\n")
	payloadB := []byte("#!/bin/sh\necho b\n")
	payloadF := []byte("#!/bin/sh\necho fallback\n")
	write(t, def.Dir, "dl/a", string(payloadA))
	write(t, def.Dir, "dl/b", string(payloadB))
	write(t, def.Dir, "dl/fallback", string(payloadF))
	write(t, def.Dir, "setup.sh", "touch \"$FACTORY_TOOLS_BIN/from-script\"\n")
	fileURL := func(rel string) string { return "file://" + filepath.Join(def.Dir, "dl", rel) }
	withTools := func(d core.Definition, tools map[string]ToolSpec, roleTools ...string) core.Definition {
		rk := Config(d)
		rk.Tools = tools
		rk.Roles["dev"] = RoleSpec{Tools: roleTools}
		d.Factory = Set(d.Factory, rk)
		return d
	}
	def = withTools(def, map[string]ToolSpec{
		"a": {
			Bin: []BinToolSpec{
				{Name: "fallback", URL: fileURL("fallback"), SHA256: sums(payloadF)},
				{Name: "platform", URL: fileURL("b"), URLs: map[string]string{platform: fileURL("a")}, SHA256: sums(payloadA)},
			},
			Script: "setup.sh",
		},
		"b": {Bin: []BinToolSpec{{Name: "toolb", URL: fileURL("b"), SHA256: sums(payloadB)}}},
	}, "a", "b")

	root := t.TempDir()
	bins, err := EnsureTools(context.Background(), root, ResolveTools(def, "", "dev", nil), def.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(bins) != 2 || bins[0] == bins[1] {
		t.Fatalf("want two distinct bin dirs, got %q", bins)
	}
	// urls[os/arch] wins over url, which is the fallback.
	if b, err := os.ReadFile(filepath.Join(bins[0], "platform")); err != nil || !bytes.Equal(b, payloadA) {
		t.Fatalf("platform url: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(bins[0], "fallback")); err != nil || !bytes.Equal(b, payloadF) {
		t.Fatalf("fallback url: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(bins[0], "from-script")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bins[1], "toolb")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bins[1], "from-script")); !os.IsNotExist(err) {
		t.Fatal("tool b must not see tool a's script output")
	}

	// A repeat run is a no-op, even when the sources are gone.
	if err := os.Remove(filepath.Join(bins[1], "toolb")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(def.Dir, "dl", "b")); err != nil {
		t.Fatal(err)
	}
	again, err := EnsureTools(context.Background(), root, ResolveTools(def, "", "dev", nil), def.Dir)
	if err != nil || !slices.Equal(again, bins) {
		t.Fatalf("repeat run: %q %v", again, err)
	}
	if _, err := os.Stat(filepath.Join(bins[1], "toolb")); !os.IsNotExist(err) {
		t.Fatal("expected cache hit to skip install")
	}

	// A checksum mismatch fails and leaves no marker.
	badRoot := t.TempDir()
	bad := withTools(def, map[string]ToolSpec{"a": {Bin: []BinToolSpec{{Name: "x", URL: fileURL("a"),
		SHA256: map[string]string{platform: strings.Repeat("0", 64)}}}}}, "a")
	if _, err := EnsureTools(context.Background(), badRoot, ResolveTools(bad, "", "dev", nil), def.Dir); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("want mismatch, got %v", err)
	}
	if markers := readyMarkers(t, badRoot); len(markers) != 0 {
		t.Fatalf("marker after failed install: %q", markers)
	}

	// No url for the running platform.
	none := withTools(def, map[string]ToolSpec{"a": {Bin: []BinToolSpec{{Name: "x",
		URLs: map[string]string{"other/arch": fileURL("a")}, SHA256: sums(payloadA)}}}}, "a")
	if _, err := EnsureTools(context.Background(), t.TempDir(), ResolveTools(none, "", "dev", nil), def.Dir); err == nil || !strings.Contains(err.Error(), platform) {
		t.Fatalf("want missing url for %s, got %v", platform, err)
	}
}

func TestScriptToolRunsInTheGivenWorkDir(t *testing.T) {
	def, work := newDef(t), t.TempDir()
	write(t, def.Dir, "checks.sh", `pwd -P > "$FACTORY_TOOLS_BIN/pwd"
	if [ -e failing.txt ]; then echo "checks failed in $(pwd -P)"; exit 1; fi
	`)
	// A failing check in the definition checkout must not reach the run's tool install.
	write(t, def.Dir, "failing.txt", "x")
	tools := []Tool{{Name: "checks", Spec: ToolSpec{Script: "checks.sh"}, Dir: def.Dir}}
	bins, err := EnsureTools(context.Background(), t.TempDir(), tools, work)
	if err != nil {
		t.Fatalf("a dirty definition checkout must not fail the work dir's checks: %v", err)
	}
	real, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	if got, rerr := os.ReadFile(filepath.Join(bins[0], "pwd")); rerr != nil || strings.TrimSpace(string(got)) != real {
		t.Fatalf("script cwd = %q (%v), want %q", got, rerr, real)
	}

	// The same failing check inside the work dir fails the install and names the script's reason.
	write(t, work, "failing.txt", "x")
	if _, err := EnsureTools(context.Background(), t.TempDir(), tools, work); err == nil || !strings.Contains(err.Error(), "checks failed in "+real) {
		t.Fatalf("a failing check in the work dir must fail the install, got %v", err)
	}
}

func readyMarkers(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == ".ready" {
			out = append(out, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestListDownloadHosts(t *testing.T) {
	tools := []Tool{
		{Name: "a", Spec: ToolSpec{Bin: []BinToolSpec{
			{URL: "https://one.example/x.tgz", URLs: map[string]string{"linux/amd64": "https://two.example/x.tgz"}},
			{URL: "file:///tmp/local"},
		}}},
		{Name: "b", Spec: ToolSpec{Bin: []BinToolSpec{{URL: "https://one.example/y.tgz"}, {URL: "file:///tmp/other"}}}},
	}
	if got, want := ListDownloadHosts(tools), []string{"one.example", "two.example"}; !slices.Equal(got, want) {
		t.Fatalf("hosts %q want %q", got, want)
	}
}

type bareSurface struct{ core.Surface }

type stubRuntimeSurface struct {
	core.Surface
	iso string
}

func (s stubRuntimeSurface) Isolation(core.Definition) (string, error) { return s.iso, nil }
func (stubRuntimeSurface) RunsHarness(a Agent) bool                    { return !IsLocalOnlyAgent(a) }

type stubAgent struct {
	name      string
	localOnly bool
}

func (a stubAgent) Name() string                                { return a.name }
func (a stubAgent) BuildCommand(AgentRunSpec) (AgentCmd, error) { return AgentCmd{}, nil }
func (a stubAgent) LocalOnly() bool                             { return a.localOnly }

func TestRuntimeSurfaceFailClosedAndHarnessCheck(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(Plugin()); err != nil {
		t.Fatal(err)
	}
	RegisterAgent(reg, stubAgent{name: "cloud-cli"})
	RegisterAgent(reg, stubAgent{name: "local-cli", localOnly: true})
	reg.RegisterSurface("bare", func(string, core.SurfaceConfig, *core.Registry) (core.Surface, error) { return bareSurface{}, nil })
	reg.RegisterSurface("remote", func(string, core.SurfaceConfig, *core.Registry) (core.Surface, error) {
		return stubRuntimeSurface{iso: "container"}, nil
	})

	validate := func(surfType string, agents map[string]AgentSpec, nodes map[string]core.NodeSpec) []error {
		t.Helper()
		def := core.Definition{
			Factory:  Set(core.FactoryConfig{Name: "f", Surfaces: map[string]core.SurfaceConfig{"s": {Type: surfType}}, Environments: map[string]core.EnvironmentSpec{"main": {}}}, Declared{Agents: agents}),
			Workflow: core.WorkflowConfig{Nodes: nodes},
		}
		cw, err := core.Compile(def, reg)
		if err != nil {
			t.Fatal(err)
		}
		return core.ValidateAgainstRegistry(cw, reg, "s")
	}

	// Surface without RuntimeSurface fails closed for agent nodes and reports its surface type.
	errs := validate("bare", map[string]AgentSpec{"a": {Harness: "cloud-cli"}}, map[string]core.NodeSpec{"n": {Agent: "a"}})
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), `type "bare"`) || !strings.Contains(errs[0].Error(), "RuntimeSurface") {
		t.Fatalf("bare surface with agent node: errs = %v", errs)
	}
	// Human-only workflow passes even without RuntimeSurface.
	if errs := validate("bare", map[string]AgentSpec{"h": {Harness: HarnessHuman}}, map[string]core.NodeSpec{"n": {Agent: "h"}}); len(errs) != 0 {
		t.Fatalf("bare surface with human-only node: errs = %v", errs)
	}
	// RuntimeSurface rejects local-only harnesses and accepts remote-capable harnesses.
	errs = validate("remote", map[string]AgentSpec{"a": {Harness: "local-cli"}}, map[string]core.NodeSpec{"n": {Agent: "a"}})
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), `node "n" uses harness "local-cli"`) {
		t.Fatalf("remote surface with local-only harness: errs = %v", errs)
	}
	if errs := validate("remote", map[string]AgentSpec{"a": {Harness: "cloud-cli"}}, map[string]core.NodeSpec{"n": {Agent: "a"}}); len(errs) != 0 {
		t.Fatalf("remote surface with cloud-cli harness: errs = %v", errs)
	}
}

// toolAgent stands in for a harness that ships its CLI as a default tool.
type toolAgent struct {
	pkg string
}

func (a toolAgent) Name() string                                { return "fake" }
func (a toolAgent) BuildCommand(AgentRunSpec) (AgentCmd, error) { return AgentCmd{}, nil }

func (a toolAgent) DefaultTool() (string, ToolSpec) {
	return "fake", ToolSpec{Config: map[string]any{"npm": []string{a.pkg}}}
}

func toolNames(tools []Tool) []string {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	return names
}

func TestResolveToolsUnionsAgentDefaultAndOverride(t *testing.T) {
	def := newDef(t)
	withTools := func(tools map[string]ToolSpec) {
		rk := Config(def)
		rk.Defaults.Tools = []string{"base"}
		rk.Roles["dev"] = RoleSpec{Tools: []string{"mine"}}
		rk.Tools = tools
		def.Factory = Set(def.Factory, rk)
	}
	withTools(map[string]ToolSpec{"base": {Script: "base.sh"}, "mine": {Script: "mine.sh"}, "extra": {Script: "extra.sh"}})
	def.Factory.Environments = map[string]core.EnvironmentSpec{"main": {Tools: []string{"extra", "base"}}}

	agent := toolAgent{pkg: "@example/cli@1.0.0"}
	tools := ResolveTools(def, "main", "dev", agent)
	// defaults, then environment, then role, then the agent's default tool; repeats drop to the first.
	if got, want := toolNames(tools), []string{"base", "extra", "mine", "fake"}; !slices.Equal(got, want) {
		t.Fatalf("union = %v, want %v", got, want)
	}
	if got := tools[3].Spec.Config["npm"]; !slices.Equal(toAnySlice(got), []any{"@example/cli@1.0.0"}) {
		t.Fatalf("default spec = %v", got)
	}

	// A tools entry with the same name replaces the default spec.
	withTools(map[string]ToolSpec{"base": {Script: "base.sh"}, "mine": {Script: "mine.sh"}, "extra": {Script: "extra.sh"}, "fake": {Script: "pin.sh"}})
	tools = ResolveTools(def, "main", "dev", agent)
	if got := tools[3].Spec.Script; got != "pin.sh" {
		t.Fatalf("override spec = %q", got)
	}

	// Without an agent, or with an agent that installs nothing, the union is the declared tools.
	for _, a := range []Agent{nil, noToolAgent{}} {
		if got := toolNames(ResolveTools(def, "main", "dev", a)); slices.Contains(got, "fake") {
			t.Fatalf("%T added a default tool: %v", a, got)
		}
	}
}

// noToolAgent is a harness with no default tool, such as command.
type noToolAgent struct{}

func (noToolAgent) Name() string                                { return "command" }
func (noToolAgent) BuildCommand(AgentRunSpec) (AgentCmd, error) { return AgentCmd{}, nil }

func toAnySlice(v any) []any {
	b, _ := json.Marshal(v)
	var out []any
	_ = json.Unmarshal(b, &out)
	return out
}
