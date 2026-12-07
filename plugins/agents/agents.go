// Package agent provides the built-in harness adapters that turn an AgentRunSpec into a CLI command.
package agents

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Plugin registers the built-in agent harnesses: claude, codex, pi, junie and the shell test harness.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "agents" }

func (plugin) Register(r *core.Registry) error {
	for _, a := range []core.Agent{claude, codex, pi, junie, shell} {
		r.RegisterAgent(a)
	}
	return nil
}

// harness is one CLI adapter: a binary, its argument builder, and an optional MCP config flag.
type harness struct {
	name    string
	binary  string
	args    func(spec core.AgentRunSpec) ([]string, error)
	mcpFlag func(path string) []string // nil when the CLI has no MCP config flag
}

var (
	claude = harness{
		name:   "claude",
		binary: "claude",
		args: func(s core.AgentRunSpec) ([]string, error) {
			// Claude Code has no reasoning flag in this adapter; --effort is passed when set.
			args := []string{"-p"}
			args = appendFlag(args, "--model", s.Model)
			return appendFlag(args, "--effort", s.Reasoning), nil
		},
		mcpFlag: func(p string) []string { return []string{"--mcp-config", p} },
	}

	codex = harness{
		name:   "codex",
		binary: "codex",
		args: func(s core.AgentRunSpec) ([]string, error) {
			args := []string{"exec"}
			args = appendFlag(args, "--model", s.Model)
			if s.Reasoning != "" {
				args = append(args, "-c", "model_reasoning_effort="+s.Reasoning)
			}
			return append(args, "-"), nil // "-" reads the prompt from stdin
		},
	}

	pi = harness{
		name:   "pi",
		binary: "pi",
		args: func(s core.AgentRunSpec) ([]string, error) {
			args := []string{"-p"}
			args = appendFlag(args, "--model", s.Model)
			return appendFlag(args, "--thinking", s.Reasoning), nil
		},
		mcpFlag: func(p string) []string { return []string{"--mcp-config", p} },
	}

	junie = harness{
		name:   "junie",
		binary: "junie",
		args: func(s core.AgentRunSpec) ([]string, error) {
			if s.PromptText == "" {
				return nil, errors.New("junie takes the prompt as --task text; PromptText is empty")
			}
			// Junie has no model or MCP flag here, so the model and MCP config are not applied.
			return []string{"--task=" + s.PromptText}, nil
		},
	}

	shell = harness{
		name:   "shell",
		binary: "sh",
		args: func(s core.AgentRunSpec) ([]string, error) {
			cmd, _ := s.Settings["command"].(string)
			if cmd == "" {
				return nil, errors.New(`settings.command is required`)
			}
			return []string{"-c", cmd}, nil
		},
	}
)

// Name returns the harness name used in factory.yaml agent harness fields.
func (h harness) Name() string { return h.name }

// BuildCommand assembles the command, env, and config files for one run.
func (h harness) BuildCommand(spec core.AgentRunSpec) (core.AgentCmd, error) {
	args, err := h.args(spec)
	if err != nil {
		return core.AgentCmd{}, fmt.Errorf("%s: %w", h.name, err)
	}
	cmd := core.AgentCmd{
		Binary:     h.binary,
		Env:        runEnv(spec),
		WorkDir:    spec.WorkDir,
		PromptFile: spec.PromptFile,
	}
	if len(spec.MCPs) > 0 {
		path, err := writeMCPConfig(spec, h.name)
		if err != nil {
			return core.AgentCmd{}, fmt.Errorf("%s: %w", h.name, err)
		}
		cmd.ConfigFile = path
		if h.mcpFlag != nil {
			args = append(args, h.mcpFlag(path)...)
		}
	}
	cmd.Args = args
	return cmd, nil
}

// runEnv copies spec.Env and sets the FACTORY_* variables, which win on conflict.
func runEnv(spec core.AgentRunSpec) map[string]string {
	env := make(map[string]string, len(spec.Env)+4)
	maps.Copy(env, spec.Env)
	env["FACTORY_OUT"] = spec.OutDir
	env["FACTORY_RUN_ID"] = string(spec.RunID)
	env["FACTORY_NODE"] = spec.Node
	env["FACTORY_SKILLS_DIR"] = spec.SkillsDir
	return env
}

func appendFlag(args []string, flag, value string) []string {
	if value == "" {
		return args
	}
	return append(args, flag, value)
}

type mcpServer struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// writeMCPConfig writes the run's MCP servers as mcpServers JSON into ConfigDir.
func writeMCPConfig(spec core.AgentRunSpec, harnessName string) (string, error) {
	if spec.ConfigDir == "" {
		return "", errors.New("MCP servers require ConfigDir")
	}
	servers := make(map[string]mcpServer, len(spec.MCPs))
	for name, b := range spec.MCPs {
		servers[name] = mcpServer{Command: b.Command, Args: b.Args, Env: splitEnv(b.Env), URL: b.URL, Headers: b.Headers}
	}
	data, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode MCP config: %w", err)
	}
	path := filepath.Join(spec.ConfigDir, "mcp-"+harnessName+".json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("write MCP config: %w", err)
	}
	return path, nil
}

// splitEnv turns KEY=VALUE entries into a map; entries without "=" map to an empty value.
func splitEnv(entries []string) map[string]string {
	if len(entries) == 0 {
		return nil
	}
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		k, v, _ := strings.Cut(e, "=")
		out[k] = v
	}
	return out
}
