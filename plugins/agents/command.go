package agents

import (
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

//go:embed doc_command.md
var docCommand string

// placeholderRe matches only lowercase names, so literal braces such as JSON in an argument pass through.
var placeholderRe = regexp.MustCompile(`\{[a-z_]+\}`)

// command is a harness declared entirely in settings: binary, args with placeholders, prompt mode, MCP format.
type command struct{}

func (command) Name() string { return "command" }

// BuildCommand reads settings.binary, settings.args, settings.stdin and settings.mcp_format.
func (command) BuildCommand(spec core.AgentRunSpec) (core.AgentCmd, error) {
	cmd, err := buildCustom(spec)
	if err != nil {
		return core.AgentCmd{}, fmt.Errorf("command: %w", err)
	}
	return cmd, nil
}

func buildCustom(spec core.AgentRunSpec) (core.AgentCmd, error) {
	binary, _ := spec.Settings["binary"].(string)
	if binary == "" {
		return core.AgentCmd{}, errors.New("settings.binary is required")
	}
	cmd := core.AgentCmd{Binary: binary, Env: runEnv(spec), WorkDir: spec.WorkDir}
	if stdin, _ := spec.Settings["stdin"].(bool); stdin {
		cmd.PromptFile = spec.PromptFile
	}
	if format, _ := spec.Settings["mcp_format"].(string); format != "" && len(spec.MCPs) > 0 {
		path, err := writeMCPConfig(spec, format)
		if err != nil {
			return core.AgentCmd{}, err
		}
		cmd.ConfigFile = path
	}
	values := map[string]string{
		"{model}": spec.Model, "{reasoning}": spec.Reasoning, "{prompt_file}": spec.PromptFile,
		"{prompt}": spec.PromptText, "{mcp_config}": cmd.ConfigFile, "{run_id}": string(spec.RunID),
		"{node}": spec.Node, "{out_dir}": spec.OutDir, "{skills_dir}": spec.SkillsDir,
	}
	items, _ := spec.Settings["args"].([]any)
	for i, item := range items {
		switch v := item.(type) {
		case string:
			s, _, err := expand(v, values)
			if err != nil {
				return core.AgentCmd{}, fmt.Errorf("settings.args[%d]: %w", i, err)
			}
			cmd.Args = append(cmd.Args, s)
		case []any: // an optional group: dropped whole when any placeholder in it is empty
			group, drop := make([]string, 0, len(v)), false
			for j, g := range v {
				gs, ok := g.(string)
				if !ok {
					return core.AgentCmd{}, fmt.Errorf("settings.args[%d][%d]: want a string, got %T", i, j, g)
				}
				s, empty, err := expand(gs, values)
				if err != nil {
					return core.AgentCmd{}, fmt.Errorf("settings.args[%d][%d]: %w", i, j, err)
				}
				group, drop = append(group, s), drop || empty
			}
			if !drop {
				cmd.Args = append(cmd.Args, group...)
			}
		default:
			return core.AgentCmd{}, fmt.Errorf("settings.args[%d]: want a string or a list of strings, got %T", i, item)
		}
	}
	return cmd, nil
}

// expand substitutes placeholders in s and reports whether any of them was empty.
func expand(s string, values map[string]string) (string, bool, error) {
	empty := false
	var bad string
	out := placeholderRe.ReplaceAllStringFunc(s, func(p string) string {
		v, ok := values[p]
		if !ok {
			bad = p
		}
		empty = empty || v == ""
		return v
	})
	if bad != "" {
		return "", false, fmt.Errorf("unknown placeholder %s in %q", bad, strings.TrimSpace(s))
	}
	return out, empty, nil
}
