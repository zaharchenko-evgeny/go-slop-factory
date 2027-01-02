// Package agent provides the built-in harness adapters that turn an AgentRunSpec into a CLI command.
package agents

import (
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Plugin registers the built-in agent harnesses: claude, codex, pi, junie, the shell test harness and the settings-driven command harness.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "agents" }

func (plugin) Register(r *core.Registry) error {
	for _, a := range []harness{claude, codex, pi, junie, shell} {
		runtimekit.RegisterAgent(r, a)
		core.RegisterProviderDoc(r, core.ProviderDoc{
			Kind: core.DocKindAgent, Name: a.name, ConfigPath: "factory.yaml: agents.<name>",
			Summary: a.summary, Doc: a.doc,
		})
	}
	runtimekit.RegisterAgent(r, command{})
	r.RegisterDomain(domain())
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
	skillDir  string
	npmPkg    string // pinned CLI package for DefaultTool; empty when the harness installs nothing
	stdin     bool
	script    bool
	localOnly bool
	session   func(runtimekit.AgentRunSpec) (string, func([]byte) string)
	args      func(spec runtimekit.AgentRunSpec) ([]string, error)
	mcpFormat string                     // runtimekit.MCPFormat*; empty when the harness writes no MCP config
	mcpFlag   func(path string) []string // nil when the CLI has no MCP config flag
	summary   string                     // one-line ProviderDoc summary
	doc       string                     // embedded ProviderDoc Markdown
}

// DefaultTool installs the harness CLI from its pinned npm package, so a tools entry with the same
// name is optional. The command harness implements no ToolProvider and installs nothing.
func (h harness) DefaultTool() (string, runtimekit.ToolSpec) {
	if h.npmPkg == "" {
		return "", runtimekit.ToolSpec{}
	}
	return h.name, runtimekit.ToolSpec{Config: map[string]any{"npm": []string{h.npmPkg}}}
}

var (
	claude = harness{
		name:     "claude",
		binary:   "claude",
		skillDir: ".claude/skills",
		npmPkg:   "@anthropic-ai/claude-code@2.1.346",
		stdin:    true,
		session:  assignedSession,
		args: func(s runtimekit.AgentRunSpec) ([]string, error) {
			// Claude Code has no reasoning flag in this adapter; --effort is passed when set.
			// stream-json logs every step of the agent, not only its result; print mode needs --verbose for it.
			args := []string{"-p", "--output-format", "stream-json", "--verbose"}
			args = appendFlag(args, "--model", s.Model)
			args = appendFlag(args, "--effort", s.Reasoning)
			if s.ResumeSessionID != "" {
				return append(args, "--resume", s.ResumeSessionID), nil
			}
			return appendFlag(args, "--session-id", s.SessionID), nil
		},
		mcpFormat: runtimekit.MCPFormatTyped,
		mcpFlag:   func(p string) []string { return []string{"--mcp-config", p} },
		summary:   "Claude Code CLI (claude -p --output-format stream-json) with --model, --effort and --mcp-config",
		doc:       docClaude,
	}

	codex = harness{
		name:     "codex",
		binary:   "codex",
		skillDir: ".codex/skills",
		npmPkg:   "@openai/codex@0.177.3",
		stdin:    true,
		session: func(s runtimekit.AgentRunSpec) (string, func([]byte) string) {
			if s.ResumeSessionID != "" {
				return s.ResumeSessionID, nil
			}
			return "", codexSessionID
		},
		args: func(s runtimekit.AgentRunSpec) ([]string, error) {
			args := []string{"exec"}
			if s.ResumeSessionID != "" {
				args = append(args, "resume")
			}
			args = append(args, "--json")
			args = appendFlag(args, "--model", s.Model)
			if s.Reasoning != "" {
				args = append(args, "-c", "model_reasoning_effort="+s.Reasoning)
			}
			if s.ResumeSessionID != "" {
				args = append(args, s.ResumeSessionID)
			}
			return append(args, "-"), nil // "-" reads the prompt from stdin
		},
		mcpFormat: runtimekit.MCPFormatStandard,
		summary:   "Codex CLI (codex exec --json) with --model and model_reasoning_effort",
		doc:       docCodex,
	}

	pi = harness{
		name:     "pi",
		binary:   "pi",
		skillDir: ".pi/skills",
		npmPkg:   "@earendil-works/pi-coding-agent@1.10.0",
		stdin:    true,
		session:  assignedSession,
		args: func(s runtimekit.AgentRunSpec) ([]string, error) {
			args := []string{"-p", "--mode", "json"}
			args = appendFlag(args, "--model", s.Model)
			args = appendFlag(args, "--thinking", s.Reasoning)
			if s.ResumeSessionID != "" {
				return append(args, "--session", s.ResumeSessionID), nil
			}
			return appendFlag(args, "--session-id", s.SessionID), nil
		},
		mcpFormat: runtimekit.MCPFormatStandard,
		mcpFlag:   func(p string) []string { return []string{"--mcp-config", p} },
		summary:   "Pi coding agent (pi -p --mode json) with --model, --thinking and --mcp-config",
		doc:       docPi,
	}

	junie = harness{
		name:     "junie",
		binary:   "junie",
		skillDir: ".junie/skills",
		npmPkg:   "@jetbrains/junie@3110.7.0",
		session: func(s runtimekit.AgentRunSpec) (string, func([]byte) string) {
			if s.ResumeSessionID != "" {
				return s.ResumeSessionID, nil
			}
			return "", junieSessionID
		},
		args: func(s runtimekit.AgentRunSpec) ([]string, error) {
			if s.PromptText == "" {
				return nil, errors.New("junie takes the prompt as --task text; PromptText is empty")
			}
			// Junie has no model or MCP flag here, so the model and MCP config are not applied.
			args := []string{"--task=" + s.PromptText, "--output-format", "json-stream"}
			if s.ResumeSessionID != "" {
				args = append(args, "--session-id", s.ResumeSessionID, "--resume")
			}
			return args, nil
		},
		summary: "Junie CLI (junie --task); model and reasoning are not applied",
		doc:     docJunie,
	}

	shell = harness{
		name:      "shell",
		binary:    "sh",
		localOnly: true,
		script:    true,
		args: func(s runtimekit.AgentRunSpec) ([]string, error) {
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

var (
	_ runtimekit.LocalOnlyAgent = harness{}
	_ runtimekit.ScriptAgent    = harness{}
)

// Name returns the harness name used in factory.yaml agent harness fields.
func (h harness) Name() string { return h.name }

// LocalOnly reports whether this harness can only run locally.
func (h harness) LocalOnly() bool { return h.localOnly }

// RunsScript reports whether the harness runs a command instead of a model.
func (h harness) RunsScript() bool { return h.script }

// SkillDir returns the project-relative directory where embedded factory skills belong for this harness.
func (h harness) SkillDir() string { return h.skillDir }

// BuildCommand assembles the command, env, and config files for one run.
func (h harness) BuildCommand(spec runtimekit.AgentRunSpec) (runtimekit.AgentCmd, error) {
	var sessionFromLine func([]byte) string
	if spec.TrackSession && h.session != nil {
		spec.SessionID, sessionFromLine = h.session(spec)
	}
	args, err := h.args(spec)
	if err != nil {
		return runtimekit.AgentCmd{}, fmt.Errorf("%s: %w", h.name, err)
	}
	cmd := runtimekit.AgentCmd{
		Binary:          h.binary,
		SessionID:       spec.SessionID,
		SessionFromLine: sessionFromLine,
		Env:             runEnv(spec),
		WorkDir:         spec.WorkDir,
	}
	if h.stdin {
		cmd.PromptFile = spec.PromptFile
	}
	if len(spec.MCPs) > 0 && h.mcpFormat != "" {
		path, err := writeMCPConfig(spec, h.mcpFormat)
		if err != nil {
			return runtimekit.AgentCmd{}, fmt.Errorf("%s: %w", h.name, err)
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
func runEnv(spec runtimekit.AgentRunSpec) map[string]string {
	env := make(map[string]string, len(spec.Env)+4)
	maps.Copy(env, spec.Env)
	env[runtimekit.EnvRunID] = string(spec.RunID)
	env[runtimekit.EnvNode] = spec.Node
	env[runtimekit.EnvSkillsDir] = spec.SkillsDir
	return env
}

func appendFlag(args []string, flag, value string) []string {
	if value == "" {
		return args
	}
	return append(args, flag, value)
}

// writeMCPConfig writes the run's MCP servers into ConfigDir; runtime owns the file format.
func writeMCPConfig(spec runtimekit.AgentRunSpec, format string) (string, error) {
	if spec.ConfigDir == "" {
		return "", errors.New("MCP servers require ConfigDir")
	}
	return runtimekit.WriteHarnessMCPConfig(format, spec.MCPs, spec.ConfigDir)
}

func assignedSession(spec runtimekit.AgentRunSpec) (string, func([]byte) string) {
	if spec.ResumeSessionID != "" {
		return spec.ResumeSessionID, nil
	}
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]), nil
}

func codexSessionID(line []byte) string {
	var event struct {
		Type     string `json:"type"`
		ThreadID string `json:"thread_id"`
	}
	if json.Unmarshal(line, &event) == nil && event.Type == "thread.started" && !strings.HasPrefix(event.ThreadID, "-") {
		return event.ThreadID
	}
	return ""
}

func junieSessionID(line []byte) string {
	var event struct {
		Type      string `json:"type"`
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(line, &event) == nil && event.Type == "session" && !strings.HasPrefix(event.SessionID, "-") {
		return event.SessionID
	}
	return ""
}
