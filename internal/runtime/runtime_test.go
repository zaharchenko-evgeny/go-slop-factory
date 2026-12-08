package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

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
	return core.Definition{Dir: dir, Factory: core.FactoryConfig{
		Roles: map[string]core.RoleSpec{"dev": {}},
	}}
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
	def.Factory.Skills = map[string]core.SkillSpec{"s1": {Path: "skills/s1", SHA256: sum}}
	def.Factory.Defaults.Skills = []string{"s1"}
	def.Factory.Roles["dev"] = core.RoleSpec{Skills: []string{"s1"}}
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

func TestMCPResolveAndWrite(t *testing.T) {
	def := newDef(t)
	def.Factory.MCPs = map[string]core.MCPSpec{
		"gh":  {Local: &core.LocalMCPBinding{URL: "https://${HOST}/mcp", Headers: map[string]string{"Authorization": "Bearer ${TOKEN}"}}},
		"fs":  {Local: &core.LocalMCPBinding{Command: "npx", Args: []string{"srv", "${ROOT}"}, Env: []string{"TOKEN"}}},
		"air": {Bindings: map[string]any{"air": map[string]any{"connector": "c"}}},
	}
	def.Factory.Defaults.MCPs = []string{"gh", "air"}
	def.Factory.Roles["dev"] = core.RoleSpec{MCPs: []string{"fs", "gh"}}
	vars := map[string]string{"HOST": "h.io", "TOKEN": "tok", "ROOT": "/r"}
	got, err := ResolveLocalMCPs(def, "dev", func(k string) string { return vars[k] })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["gh"].URL != "https://h.io/mcp" || got["gh"].Headers["Authorization"] != "Bearer tok" ||
		got["fs"].Args[1] != "/r" || got["fs"].Env[0] != "TOKEN=tok" {
		t.Fatalf("unexpected %+v", got)
	}
	for _, h := range []string{"claude", "codex", "pi", "junie"} {
		p, err := WriteHarnessMCPConfig(h, got, filepath.Join(t.TempDir(), h))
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
		if cfg.MCPServers["fs"]["command"] != "npx" || cfg.MCPServers["gh"]["url"] != "https://h.io/mcp" {
			t.Fatalf("%s: %s", h, b)
		}
	}
	if _, err := WriteHarnessMCPConfig("nope", got, t.TempDir()); err == nil {
		t.Fatal("want unsupported harness error")
	}
	def.Factory.Roles["dev"] = core.RoleSpec{MCPs: []string{"missing"}}
	if _, err := ResolveLocalMCPs(def, "dev", nil); err == nil {
		t.Fatal("want undefined mcp error")
	}
}

func TestServeStdioMCP(t *testing.T) {
	out := t.TempDir()
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"factory_outcome","arguments":{"node":"n","outcome":"done","summary":"s"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"factory_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"factory_outcome","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"bogus"}`,
	}, "\n") + "\n"
	var w bytes.Buffer
	status := func() (any, error) { return map[string]any{"stage": "dev"}, nil }
	if err := ServeStdioMCP(context.Background(), strings.NewReader(in), &w, out, status); err != nil {
		t.Fatal(err)
	}
	var resps []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(w.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		resps = append(resps, m)
	}
	if len(resps) != 6 { // notification gets no reply
		t.Fatalf("want 6 responses, got %d: %s", len(resps), w.String())
	}
	if !strings.Contains(w.String(), "factory_outcome") || !strings.Contains(w.String(), "factory_status") {
		t.Fatal("tools/list missing tools")
	}
	if !strings.Contains(w.String(), `stage\":\"dev`) {
		t.Fatalf("status missing: %s", w.String())
	}
	if resps[4]["result"].(map[string]any)["isError"] != true {
		t.Fatal("empty outcome should be a tool error")
	}
	if resps[5]["error"] == nil {
		t.Fatal("unknown method should error")
	}
	rep, err := ReadOutcome(out)
	if err != nil || rep.Outcome != "done" || rep.Node != "n" || rep.DataString("summary") != "s" {
		t.Fatalf("outcome %+v %v", rep, err)
	}
}

func TestServeStdioMCPContextCancel(t *testing.T) {
	pr, pw := ioPipe()
	defer pw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := ServeStdioMCP(ctx, pr, &bytes.Buffer{}, t.TempDir(), nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestToolsHashAndEnsureHostTools(t *testing.T) {
	def := newDef(t)
	payload := []byte("#!/bin/sh\necho hi\n")
	write(t, def.Dir, "dl/mytool", string(payload))
	sum := sha256.Sum256(payload)
	platform := goruntime.GOOS + "/" + goruntime.GOARCH
	write(t, def.Dir, "setup.sh", "touch \"$FACTORY_TOOLS_BIN/from-script\"\n")
	def.Factory.Tools = map[string]core.ToolSpec{
		"a": {Bin: []core.BinToolSpec{{Name: "mytool", URL: "file://" + filepath.Join(def.Dir, "dl/mytool"),
			SHA256: map[string]string{platform: hex.EncodeToString(sum[:])}}}, Script: "setup.sh", UV: []string{"ruff"}},
		"b": {NPM: []string{"left-pad"}, DockerLayer: "RUN echo layer"},
	}
	def.Factory.Environments = map[string]core.EnvironmentSpec{"e": {Tools: []string{"b"}}}
	def.Factory.Roles["dev"] = core.RoleSpec{Tools: []string{"a"}}

	h1, h2 := ToolsHash(def, "e", "dev"), ToolsHash(def, "e", "dev")
	if h1 != h2 || len(h1) != 16 {
		t.Fatalf("hash %q %q", h1, h2)
	}
	if ToolsHash(def, "", "dev") == h1 {
		t.Fatal("hash should depend on environment tools")
	}
	snip := RenderDockerToolSnippet(def, "e", "dev")
	if snip != RenderDockerToolSnippet(def, "e", "dev") || !strings.Contains(snip, "RUN npm install -g 'left-pad'") ||
		!strings.Contains(snip, "RUN uv tool install 'ruff'") || !strings.Contains(snip, "RUN echo layer") {
		t.Fatalf("snippet:\n%s", snip)
	}

	// uv/npm are only exercised in the snippet; use a host-installable subset.
	hostDef := def
	hostDef.Factory.Tools = map[string]core.ToolSpec{"a": {Bin: def.Factory.Tools["a"].Bin, Script: "setup.sh"}}
	hostDef.Factory.Environments = nil
	base := t.TempDir()
	bin, err := EnsureHostTools(context.Background(), hostDef, "", "dev", base)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(bin, "mytool")); err != nil || !bytes.Equal(b, payload) {
		t.Fatalf("download: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(bin, "from-script")); err != nil {
		t.Fatal(err)
	}
	// cache hit: removing the binary must not trigger a re-download.
	os.Remove(filepath.Join(bin, "mytool"))
	if _, err := EnsureHostTools(context.Background(), hostDef, "", "dev", base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bin, "mytool")); !os.IsNotExist(err) {
		t.Fatal("expected cache hit to skip install")
	}

	// bad checksum fails and leaves no marker.
	bad := hostDef
	spec := bad.Factory.Tools["a"]
	spec.Bin = []core.BinToolSpec{{Name: "mytool", URL: spec.Bin[0].URL, SHA256: map[string]string{platform: strings.Repeat("0", 64)}}}
	bad.Factory.Tools = map[string]core.ToolSpec{"a": spec}
	if _, err := EnsureHostTools(context.Background(), bad, "", "dev", t.TempDir()); err == nil || !strings.Contains(err.Error(), "mismatch") {
		t.Fatalf("want mismatch, got %v", err)
	}
}

func TestOutcomeAtomicWriteRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "out")
	if _, err := ReadOutcome(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("want ErrNotExist, got %v", err)
	}
	if err := WriteOutcome(dir, core.OutcomeReport{Node: "n"}); err == nil {
		t.Fatal("want error for empty outcome")
	}
	if err := WriteOutcome(dir, core.OutcomeReport{Node: "n", Outcome: "ok", Note: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := WriteOutcome(dir, core.OutcomeReport{Node: "n", Outcome: "again"}); err != nil {
		t.Fatal(err)
	}
	r, err := ReadOutcome(dir)
	if err != nil || r.Outcome != "again" {
		t.Fatalf("%+v %v", r, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestOutcomeFileKeepsDataFlat(t *testing.T) {
	dir := t.TempDir()
	rep := core.OutcomeReport{Node: "n", Outcome: "done", Data: map[string]any{"summary": "s", "reviewers": []any{"a"}}}
	if err := WriteOutcome(dir, rep); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, outcomeFile))
	if err != nil || !strings.Contains(string(raw), `"summary"`) || strings.Contains(string(raw), `"data"`) {
		t.Fatalf("outcome file must be flat: %s %v", raw, err)
	}
	got, err := ReadOutcome(dir)
	if err != nil || got.DataString("summary") != "s" || len(got.Data["reviewers"].([]any)) != 1 {
		t.Fatalf("got %+v %v", got, err)
	}
}
