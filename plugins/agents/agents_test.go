package agents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func baseSpec(t *testing.T) runtimekit.AgentRunSpec {
	t.Helper()
	return runtimekit.AgentRunSpec{
		RunID:      "run-1",
		Node:       "implement",
		Model:      "claude-sonnet-5-5",
		Reasoning:  "high",
		PromptText: "do the thing",
		PromptFile: "/tmp/prompt.md",
		WorkDir:    "/tmp/work",
		SkillsDir:  "/tmp/skills",
		ConfigDir:  t.TempDir(),
		OutDir:     "/tmp/out",
		Env:        map[string]string{"EXTRA": "1", "FACTORY_NODE": "overridden"},
	}
}

func TestPluginRegistersAllHarnesses(t *testing.T) {
	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	want := []string{"claude", "codex", "command", "junie", "pi", "shell"}
	if got := runtimekit.ListAgents(r); !slices.Equal(got, want) {
		t.Fatalf("agents = %v, want %v", got, want)
	}
}

func TestBuildCommandPerHarness(t *testing.T) {
	tests := []struct {
		agent      runtimekit.Agent
		wantBinary string
		wantArgs   []string
	}{
		{claude, "claude", []string{"-p", "--output-format", "json", "--model", "claude-sonnet-5-5", "--effort", "high"}},
		{codex, "codex", []string{"exec", "--json", "--model", "claude-sonnet-5-5", "-c", "model_reasoning_effort=high", "-"}},
		{pi, "pi", []string{"-p", "--mode", "json", "--model", "claude-sonnet-5-5", "--thinking", "high"}},
		{junie, "junie", []string{"--task=do the thing", "--output-format", "json-stream"}},
	}
	for _, tt := range tests {
		t.Run(tt.agent.Name(), func(t *testing.T) {
			spec := baseSpec(t)
			// No MCPs here, so each command is exactly its harness flags.
			cmd, err := tt.agent.BuildCommand(spec)
			if err != nil {
				t.Fatalf("BuildCommand: %v", err)
			}
			if cmd.Binary != tt.wantBinary {
				t.Errorf("Binary = %q, want %q", cmd.Binary, tt.wantBinary)
			}
			if !slices.Equal(cmd.Args, tt.wantArgs) {
				t.Errorf("Args = %v, want %v", cmd.Args, tt.wantArgs)
			}
			wantPrompt := "/tmp/prompt.md"
			if tt.agent.Name() == "junie" || tt.agent.Name() == "shell" {
				wantPrompt = ""
			}
			if cmd.WorkDir != "/tmp/work" || cmd.PromptFile != wantPrompt {
				t.Errorf("WorkDir/PromptFile = %q/%q (want prompt %q)", cmd.WorkDir, cmd.PromptFile, wantPrompt)
			}
			if cmd.ConfigFile != "" {
				t.Errorf("ConfigFile = %q, want empty without MCPs", cmd.ConfigFile)
			}
		})
	}
}

func TestBuildCommandOmitsUnsetModelAndReasoning(t *testing.T) {
	spec := baseSpec(t)
	spec.Model, spec.Reasoning = "", ""
	cmd, err := pi.BuildCommand(spec)
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if want := []string{"-p", "--mode", "json"}; !slices.Equal(cmd.Args, want) {
		t.Fatalf("Args = %v, want %v", cmd.Args, want)
	}
}

func TestBuildCommandEnv(t *testing.T) {
	spec := baseSpec(t)
	cmd, err := claude.BuildCommand(spec)
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	want := map[string]string{
		"FACTORY_OUT":        "/tmp/out",
		"FACTORY_RUN_ID":     "run-1",
		"FACTORY_NODE":       "implement", // factory value beats spec.Env
		"FACTORY_SKILLS_DIR": "/tmp/skills",
		"EXTRA":              "1",
	}
	for k, v := range want {
		if got := cmd.Env[k]; got != v {
			t.Errorf("Env[%s] = %q, want %q", k, got, v)
		}
	}
}

func TestBuildCommandKeepsObserverEnv(t *testing.T) {
	for _, h := range []runtimekit.Agent{claude, codex, pi, junie, shell} {
		spec := baseSpec(t)
		spec.Settings = map[string]any{"command": "true"}
		spec.Env["TRACEPARENT"] = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
		spec.Env["OTEL_EXPORTER_OTLP_ENDPOINT"] = "http://localhost:4318"
		cmd, err := h.BuildCommand(spec)
		if err != nil {
			t.Fatalf("%s BuildCommand: %v", h.Name(), err)
		}
		for _, k := range []string{"TRACEPARENT", "OTEL_EXPORTER_OTLP_ENDPOINT"} {
			if cmd.Env[k] != spec.Env[k] {
				t.Errorf("%s Env[%s] = %q, want %q", h.Name(), k, cmd.Env[k], spec.Env[k])
			}
		}
	}
}

func TestClaudeMCPConfig(t *testing.T) {
	spec := baseSpec(t)
	spec.MCPs = map[string]runtimekit.LocalMCPBinding{
		"youtrack": {Command: "npx", Args: []string{"-y", "yt-mcp"}, Env: []string{"TOKEN=abc"}},
	}
	cmd, err := claude.BuildCommand(spec)
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if cmd.ConfigFile == "" || filepath.Dir(cmd.ConfigFile) != spec.ConfigDir {
		t.Fatalf("ConfigFile = %q, want a file in %s", cmd.ConfigFile, spec.ConfigDir)
	}
	tail := cmd.Args[len(cmd.Args)-2:]
	if !slices.Equal(tail, []string{"--mcp-config", cmd.ConfigFile}) {
		t.Fatalf("Args tail = %v, want --mcp-config %s", tail, cmd.ConfigFile)
	}
	data, err := os.ReadFile(cmd.ConfigFile)
	if err != nil {
		t.Fatalf("read MCP config: %v", err)
	}
	var got struct {
		MCPServers map[string]struct {
			Type    string            `json:"type"`
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("parse MCP config: %v", err)
	}
	yt := got.MCPServers["youtrack"]
	if yt.Type != "stdio" || yt.Command != "npx" || !slices.Equal(yt.Args, []string{"-y", "yt-mcp"}) || yt.Env["TOKEN"] != "abc" {
		t.Fatalf("youtrack server = %+v", yt)
	}
}

func TestCodexWritesMCPConfigWithoutFlag(t *testing.T) {
	spec := baseSpec(t)
	spec.MCPs = map[string]runtimekit.LocalMCPBinding{"docs": {URL: "https://example.com/mcp"}}
	cmd, err := codex.BuildCommand(spec)
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if cmd.ConfigFile == "" {
		t.Fatal("ConfigFile empty, want MCP config written")
	}
	if data, err := os.ReadFile(cmd.ConfigFile); err != nil || strings.Contains(string(data), `"type"`) {
		t.Fatalf("MCP config = %s, %v; want the standard format without type", data, err)
	}
	if slices.Contains(cmd.Args, "--mcp-config") || cmd.Args[len(cmd.Args)-1] != "-" {
		t.Fatalf("Args = %v, want no MCP flag and prompt stdin marker last", cmd.Args)
	}
}

func TestMCPWithoutConfigDirFails(t *testing.T) {
	spec := baseSpec(t)
	spec.ConfigDir = ""
	spec.MCPs = map[string]runtimekit.LocalMCPBinding{"docs": {URL: "https://example.com/mcp"}}
	if _, err := claude.BuildCommand(spec); err == nil {
		t.Fatal("BuildCommand succeeded without ConfigDir, want error")
	}
}

func TestJunieRequiresPromptText(t *testing.T) {
	spec := baseSpec(t)
	spec.PromptText = ""
	if _, err := junie.BuildCommand(spec); err == nil {
		t.Fatal("BuildCommand succeeded without PromptText, want error")
	}
}

func TestShellRunsSettingsCommand(t *testing.T) {
	spec := baseSpec(t)
	spec.Settings = map[string]any{"command": "echo hi > $FACTORY_OUT/x"}
	cmd, err := shell.BuildCommand(spec)
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if cmd.Binary != "sh" || !slices.Equal(cmd.Args, []string{"-c", "echo hi > $FACTORY_OUT/x"}) {
		t.Fatalf("command = %s %v", cmd.Binary, cmd.Args)
	}
}

func TestShellRequiresCommand(t *testing.T) {
	if _, err := shell.BuildCommand(baseSpec(t)); err == nil {
		t.Fatal("BuildCommand succeeded without settings.command, want error")
	}
}

func TestSessionCommands(t *testing.T) {
	for _, tt := range []struct {
		agent        runtimekit.Agent
		startFlag    string
		resumeFlag   string
		sessionEvent string
	}{
		{claude, "--session-id", "--resume", ""},
		{codex, "--json", "resume", `{"type":"thread.started","thread_id":"session-123"}`},
		{pi, "--session-id", "--session", ""},
		{junie, "json-stream", "--resume", `{"type":"session","sessionId":"session-123"}`},
	} {
		t.Run(tt.agent.Name(), func(t *testing.T) {
			spec := baseSpec(t)
			spec.TrackSession = true
			start, err := tt.agent.BuildCommand(spec)
			if err != nil || !slices.Contains(start.Args, tt.startFlag) {
				t.Fatalf("start args = %v, error = %v", start.Args, err)
			}
			id := start.SessionID
			if start.SessionFromLine != nil {
				if id := start.SessionFromLine([]byte(`{"type":"item.completed","thread_id":"wrong"}`)); id != "" {
					t.Fatalf("session from unrelated event: %q", id)
				}
				id = start.SessionFromLine([]byte(tt.sessionEvent))
			}
			if id == "" {
				t.Fatal("start must supply or discover a session ID")
			}
			spec.ResumeSessionID = id
			resumed, err := tt.agent.BuildCommand(spec)
			if err != nil || resumed.SessionID != id || !slices.Contains(resumed.Args, id) || !slices.Contains(resumed.Args, tt.resumeFlag) {
				t.Fatalf("resume args = %v, session = %q, error = %v", resumed.Args, resumed.SessionID, err)
			}
		})
	}
}

func TestLocalOnlyHarnesses(t *testing.T) {
	for _, a := range []runtimekit.Agent{shell, command{}} {
		if !runtimekit.IsLocalOnlyAgent(a) {
			t.Errorf("harness %q must report LocalOnly=true", a.Name())
		}
	}
	for _, a := range []runtimekit.Agent{claude, codex, pi, junie} {
		if runtimekit.IsLocalOnlyAgent(a) {
			t.Errorf("harness %q must report LocalOnly=false", a.Name())
		}
	}
}

// Every built-in CLI harness is a tool of the run, pinned in Go; command installs nothing.
func TestDefaultToolPinsTheHarnessCLI(t *testing.T) {
	for _, h := range []harness{claude, codex, pi, junie} {
		tp, ok := any(h).(runtimekit.ToolProvider)
		if !ok {
			t.Fatalf("%s: harness is not a ToolProvider", h.name)
		}
		name, spec := tp.DefaultTool()
		if name != h.name || name != h.binary {
			t.Fatalf("%s: tool %q, want %q", h.name, name, h.binary)
		}
		var pkgs struct {
			NPM []string `yaml:"npm"`
		}
		if err := spec.Decode(&pkgs); err != nil {
			t.Fatalf("%s: decode spec: %v", h.name, err)
		}
		if len(pkgs.NPM) != 1 || !strings.Contains(pkgs.NPM[0], "@") || strings.HasSuffix(pkgs.NPM[0], "@") {
			t.Fatalf("%s: npm package must carry a pinned version, got %q", h.name, pkgs.NPM)
		}
	}
	if _, ok := any(command{}).(runtimekit.ToolProvider); ok {
		t.Fatal("command must not provide a default tool")
	}
	if name, _ := shell.DefaultTool(); name != "" {
		t.Fatalf("shell default tool = %q, want none", name)
	}
}
