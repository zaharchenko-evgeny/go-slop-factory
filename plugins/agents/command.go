package agents

import (
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

//go:embed doc_command.md
var docCommand string

// placeholderRe matches only lowercase names, so literal braces such as JSON in an argument pass through.
var placeholderRe = regexp.MustCompile(`\{[a-z_]+\}`)

// command is a harness declared entirely in settings: binary, args with placeholders, prompt mode, MCP format.
type command struct{}

var _ runtimekit.LocalOnlyAgent = command{}

func (command) Name() string    { return "command" }
func (command) LocalOnly() bool { return true }

// BuildCommand reads settings.binary, settings.args, settings.stdin and settings.mcp_format.
func (command) BuildCommand(spec runtimekit.AgentRunSpec) (runtimekit.AgentCmd, error) {
	cmd, err := buildCustom(spec)
	if err != nil {
		return runtimekit.AgentCmd{}, fmt.Errorf("command: %w", err)
	}
	return cmd, nil
}

func buildCustom(spec runtimekit.AgentRunSpec) (runtimekit.AgentCmd, error) {
	binary, _ := spec.Settings["binary"].(string)
	if binary == "" {
		return runtimekit.AgentCmd{}, errors.New("settings.binary is required")
	}
	cmd := runtimekit.AgentCmd{Binary: binary, WorkDir: spec.WorkDir}
	if rawEnv, ok := spec.Settings["env"]; ok {
		envMap, ok := rawEnv.(map[string]any)
		if !ok {
			return runtimekit.AgentCmd{}, fmt.Errorf("settings.env: want map, got %T", rawEnv)
		}
		merged := make(map[string]string, len(spec.Env)+len(envMap))
		for k, v := range spec.Env {
			merged[k] = v
		}
		for k, v := range envMap {
			merged[k] = fmt.Sprint(v)
		}
		spec.Env = merged
	}
	cmd.Env = runEnv(spec)
	if stdin, _ := spec.Settings["stdin"].(bool); stdin {
		cmd.PromptFile = spec.PromptFile
	}
	if format, _ := spec.Settings["mcp_format"].(string); format != "" && len(spec.MCPs) > 0 {
		path, err := writeMCPConfig(spec, format)
		if err != nil {
			return runtimekit.AgentCmd{}, err
		}
		cmd.ConfigFile = path
	}
	if rawRegex, ok := spec.Settings["session_regex"].(string); ok && rawRegex != "" {
		re, err := regexp.Compile(rawRegex)
		if err != nil {
			return runtimekit.AgentCmd{}, fmt.Errorf("settings.session_regex: %w", err)
		}
		if spec.TrackSession {
			cmd.SessionFromLine = func(line []byte) string {
				m := re.FindSubmatch(line)
				if len(m) == 0 {
					return ""
				}
				if len(m) > 1 {
					return string(m[1])
				}
				return string(m[0])
			}
		}
	}
	key := "args"
	if raw, enabled := spec.Settings["resume_args"]; spec.TrackSession && enabled {
		if items, ok := raw.([]any); !ok || len(items) == 0 {
			return runtimekit.AgentCmd{}, errors.New("settings.resume_args must be a non-empty argument list")
		}
		if cmd.SessionFromLine == nil {
			cmd.SessionID, _ = assignedSession(spec)
		} else {
			cmd.SessionID = spec.ResumeSessionID
		}
		if spec.ResumeSessionID != "" {
			key = "resume_args"
		}
	}
	values := map[string]string{
		"{session_id}": cmd.SessionID,
		"{model}":      spec.Model, "{reasoning}": spec.Reasoning, "{prompt_file}": spec.PromptFile,
		"{prompt}": spec.PromptText, "{mcp_config}": cmd.ConfigFile, "{run_id}": string(spec.RunID),
		"{node}": spec.Node, "{out_dir}": spec.OutDir, "{skills_dir}": spec.SkillsDir,
		"{work_dir}": spec.WorkDir, "{task_id}": spec.Env["FACTORY_TASK_ID"],
		"{env}": spec.Env["FACTORY_ENV"], "{branch}": spec.Env["FACTORY_BRANCH"],
	}
	rawItems, hasItems := spec.Settings[key]
	if !hasItems {
		return cmd, nil
	}
	items, ok := rawItems.([]any)
	if !ok {
		return runtimekit.AgentCmd{}, fmt.Errorf("settings.%s: want argument list, got %T", key, rawItems)
	}
	for i, item := range items {
		switch v := item.(type) {
		case string:
			s, _, err := expand(v, values)
			if err != nil {
				return runtimekit.AgentCmd{}, fmt.Errorf("settings.%s[%d]: %w", key, i, err)
			}
			cmd.Args = append(cmd.Args, s)
		case []any: // an optional group: dropped whole when any placeholder in it is empty
			group, drop := make([]string, 0, len(v)), false
			for j, g := range v {
				gs, ok := g.(string)
				if !ok {
					return runtimekit.AgentCmd{}, fmt.Errorf("settings.%s[%d][%d]: want a string, got %T", key, i, j, g)
				}
				s, empty, err := expand(gs, values)
				if err != nil {
					return runtimekit.AgentCmd{}, fmt.Errorf("settings.%s[%d][%d]: %w", key, i, j, err)
				}
				group, drop = append(group, s), drop || empty
			}
			if !drop {
				cmd.Args = append(cmd.Args, group...)
			}
		default:
			return runtimekit.AgentCmd{}, fmt.Errorf("settings.%s[%d]: want a string or a list of strings, got %T", key, i, item)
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
