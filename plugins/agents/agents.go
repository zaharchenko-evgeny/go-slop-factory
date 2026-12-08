// Package agent provides the built-in harness adapters that turn an AgentRunSpec into a CLI command.
package agents

import (
	_ "embed"
	"errors"
	"fmt"
	"maps"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/runtime"
)

// Plugin registers the built-in agent harnesses: claude, codex, pi, junie, the shell test harness and the settings-driven command harness.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "agents" }

func (plugin) Register(r *core.Registry) error {
	for _, a := range []harness{claude, codex, pi, junie, shell} {
		r.RegisterAgent(a)
		core.RegisterProviderDoc(r, core.ProviderDoc{
			Kind: core.DocKindAgent, Name: a.name, ConfigPath: "factory.yaml: agents.<name>",
			Summary: a.summary, Doc: a.doc,
		})
	}
	r.RegisterAgent(command{})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindAgent, Name: "command", ConfigPath: "factory.yaml: agents.<name>",
		Summary: "any CLI declared in settings: binary, args with placeholders, prompt mode, MCP format", Doc: docCommand,
	})
	return nil
}

var (
	//go:embed doc_claude.md
	docClaude string
	//go:embed doc_codex.md
	docCodex string
	//go:embed doc_pi.md
	docPi string
	//go:embed doc_junie.md
	docJunie string
	//go:embed doc_shell.md
	docShell string
)

// harness is one CLI adapter: a binary, its argument builder, its MCP config format and an optional MCP config flag.
type harness struct {
	name      string
	binary    string
	args      func(spec core.AgentRunSpec) ([]string, error)
	mcpFormat string                     // runtime.MCPFormat*; empty when the harness writes no MCP config
	mcpFlag   func(path string) []string // nil when the CLI has no MCP config flag
	summary   string                     // one-line ProviderDoc summary
	doc       string                     // embedded ProviderDoc Markdown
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
		mcpFormat: runtime.MCPFormatTyped,
		mcpFlag:   func(p string) []string { return []string{"--mcp-config", p} },
		summary:   "Claude Code CLI (claude -p) with --model, --effort and --mcp-config",
		doc:       docClaude,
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
		mcpFormat: runtime.MCPFormatStandard,
		summary:   "Codex CLI (codex exec) with --model and model_reasoning_effort",
		doc:       docCodex,
	}

	pi = harness{
		name:   "pi",
		binary: "pi",
		args: func(s core.AgentRunSpec) ([]string, error) {
			args := []string{"-p"}
			args = appendFlag(args, "--model", s.Model)
			return appendFlag(args, "--thinking", s.Reasoning), nil
		},
		mcpFormat: runtime.MCPFormatStandard,
		mcpFlag:   func(p string) []string { return []string{"--mcp-config", p} },
		summary:   "Pi coding agent (pi -p) with --model, --thinking and --mcp-config",
		doc:       docPi,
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
		mcpFormat: runtime.MCPFormatStandard,
		summary:   "Junie CLI (junie --task); model and reasoning are not applied",
		doc:       docJunie,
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
		summary: "runs settings.command with sh -c; for tests and scripted nodes",
		doc:     docShell,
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
	if len(spec.MCPs) > 0 && h.mcpFormat != "" {
		path, err := writeMCPConfig(spec, h.mcpFormat)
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

// writeMCPConfig writes the run's MCP servers into ConfigDir; runtime owns the file format.
func writeMCPConfig(spec core.AgentRunSpec, format string) (string, error) {
	if spec.ConfigDir == "" {
		return "", errors.New("MCP servers require ConfigDir")
	}
	return runtime.WriteHarnessMCPConfig(format, spec.MCPs, spec.ConfigDir)
}
