package runtimekit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func expandVars(s string, lookup func(string) string) string {
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		return lookup(m[2 : len(m)-1])
	})
}

// ResolveLocalMCPs merges defaults, environment, and agent MCP names and resolves their local
// bindings, expanding ${VAR} in URL, Headers, Args and Env. MCPs without a local binding are skipped.
func ResolveLocalMCPs(def core.Definition, envName, agentName string, envLookup func(string) string) (map[string]LocalMCPBinding, error) {
	d := Config(def)
	var agent AgentSpec
	if agentName != "" {
		var ok bool
		if agent, ok = d.Agents[agentName]; !ok {
			return nil, fmt.Errorf("unknown agent %q", agentName)
		}
	}
	var envMCPs []string
	if envName != "" {
		if env, ok := def.Factory.Environments[envName]; ok {
			ec, err := EnvironmentRuntime(env)
			if err != nil {
				return nil, fmt.Errorf("environment %q: %w", envName, err)
			}
			envMCPs = ec.MCPs
		}
	}
	if envLookup == nil {
		envLookup = os.Getenv
	}
	out := map[string]LocalMCPBinding{}
	for _, name := range dedupe(d.Defaults.MCPs, envMCPs, agent.MCPs) {
		spec, ok := d.MCPs[name]
		if !ok {
			return nil, fmt.Errorf("mcp %q is not defined", name)
		}
		if spec.Local == nil {
			continue
		}
		b := *spec.Local
		b.URL = expandVars(b.URL, envLookup)
		b.Args = make([]string, len(spec.Local.Args))
		for i, a := range spec.Local.Args {
			b.Args[i] = expandVars(a, envLookup)
		}
		b.Env = make([]string, len(spec.Local.Env))
		for i, e := range spec.Local.Env {
			e = expandVars(e, envLookup)
			if !strings.Contains(e, "=") {
				e += "=" + envLookup(e)
			}
			b.Env[i] = e
		}
		b.Headers = make(map[string]string, len(spec.Local.Headers))
		for k, v := range spec.Local.Headers {
			b.Headers[k] = expandVars(v, envLookup)
		}
		out[name] = b
	}
	return out, nil
}

// MCP config file formats accepted by WriteHarnessMCPConfig.
const (
	MCPFormatStandard = "standard" // servers carry no "type" field
	MCPFormatTyped    = "typed"    // servers carry "type": "http" or "stdio"
)

// WriteHarnessMCPConfig writes <configDir>/mcp-config.json as {"mcpServers": {...}} in format.
func WriteHarnessMCPConfig(format string, mcps map[string]LocalMCPBinding, configDir string) (string, error) {
	if format != MCPFormatStandard && format != MCPFormatTyped {
		return "", fmt.Errorf("unsupported MCP config format %q (want %q or %q)", format, MCPFormatStandard, MCPFormatTyped)
	}
	servers := map[string]map[string]any{}
	for name, b := range mcps {
		s := map[string]any{}
		if b.URL != "" {
			s["url"] = b.URL
			if format == MCPFormatTyped {
				s["type"] = "http"
			}
			if len(b.Headers) > 0 {
				s["headers"] = b.Headers
			}
		} else {
			s["command"] = b.Command
			if format == MCPFormatTyped {
				s["type"] = "stdio"
			}
			if len(b.Args) > 0 {
				s["args"] = b.Args
			}
			if len(b.Env) > 0 {
				env := map[string]string{}
				for _, e := range b.Env {
					k, v, _ := strings.Cut(e, "=")
					env[k] = v
				}
				s["env"] = env
			}
		}
		servers[name] = s
	}
	data, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(configDir, "mcp-config.json")
	return p, os.WriteFile(p, data, 0o600) // 0600: headers/env may hold secrets
}
