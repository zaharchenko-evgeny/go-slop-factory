package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

func expandVars(s string, lookup func(string) string) string {
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		return lookup(m[2 : len(m)-1])
	})
}

// ResolveLocalMCPs merges defaults and role MCP names and resolves their local bindings,
// expanding ${VAR} in URL, Headers, Args and Env. MCPs without a local binding are skipped.
func ResolveLocalMCPs(def core.Definition, roleName string, envLookup func(string) string) (map[string]core.LocalMCPBinding, error) {
	role, ok := def.Factory.Roles[roleName]
	if !ok {
		return nil, fmt.Errorf("unknown role %q", roleName)
	}
	if envLookup == nil {
		envLookup = os.Getenv
	}
	out := map[string]core.LocalMCPBinding{}
	for _, name := range dedupe(def.Factory.Defaults.MCPs, role.MCPs) {
		spec, ok := def.Factory.MCPs[name]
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
func WriteHarnessMCPConfig(format string, mcps map[string]core.LocalMCPBinding, configDir string) (string, error) {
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

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

var mcpTools = []map[string]any{
	{
		"name":        "factory_outcome",
		"description": "Report the final outcome of this run. Writes outcome.json.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"node":      map[string]any{"type": "string"},
				"outcome":   map[string]any{"type": "string"},
				"note":      map[string]any{"type": "string"},
				"summary":   map[string]any{"type": "string"},
				"reason":    map[string]any{"type": "string"},
				"verdict":   map[string]any{"type": "string"},
				"questions": map[string]any{"type": "string"},
				"message":   map[string]any{"type": "string"},
			},
			"additionalProperties": true, // domain payload fields land flat in OutcomeReport.Data
			"required":             []string{"outcome"},
		},
	},
	{
		"name":        "factory_status",
		"description": "Return the current factory status for this run.",
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
	},
}

func toolText(text string, isErr bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isErr,
	}
}

func handleToolCall(params json.RawMessage, outDir string, statusFn func() (any, error)) map[string]any {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return toolText("invalid params: "+err.Error(), true)
	}
	switch p.Name {
	case "factory_outcome":
		var rep core.OutcomeReport
		if err := json.Unmarshal(p.Arguments, &rep); err != nil {
			return toolText("invalid arguments: "+err.Error(), true)
		}
		if err := WriteOutcome(outDir, rep); err != nil {
			return toolText(err.Error(), true)
		}
		return toolText("outcome recorded: "+rep.Outcome, false)
	case "factory_status":
		if statusFn == nil {
			return toolText("status unavailable", true)
		}
		v, err := statusFn()
		if err != nil {
			return toolText(err.Error(), true)
		}
		b, err := json.Marshal(v)
		if err != nil {
			return toolText(err.Error(), true)
		}
		return toolText(string(b), false)
	}
	return toolText("unknown tool "+p.Name, true)
}

// ServeStdioMCP serves a minimal MCP server over newline-delimited JSON-RPC 2.0
// until r hits EOF or ctx is cancelled.
func ServeStdioMCP(ctx context.Context, r io.Reader, w io.Writer, outDir string, statusFn func() (any, error)) error {
	type line struct {
		b   []byte
		err error
	}
	lines := make(chan line)
	done := make(chan struct{})
	defer close(done)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for sc.Scan() {
			b := append([]byte(nil), sc.Bytes()...)
			select {
			case lines <- line{b: b}:
			case <-done:
				return
			}
		}
		if err := sc.Err(); err != nil {
			select {
			case lines <- line{err: err}:
			case <-done:
			}
		}
	}()

	enc := json.NewEncoder(w)
	for {
		var l line
		var ok bool
		select {
		case <-ctx.Done():
			return ctx.Err()
		case l, ok = <-lines:
			if !ok {
				return nil
			}
		}
		if l.err != nil {
			return l.err
		}
		if len(strings.TrimSpace(string(l.b))) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(l.b, &req); err != nil {
			if err := enc.Encode(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, "parse error"}}); err != nil {
				return err
			}
			continue
		}
		isNotification := len(req.ID) == 0
		resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
		switch req.Method {
		case "initialize":
			resp.Result = map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "factory", "version": "1"},
			}
		case "ping":
			resp.Result = map[string]any{}
		case "tools/list":
			sorted := append([]map[string]any(nil), mcpTools...)
			sort.Slice(sorted, func(i, j int) bool { return sorted[i]["name"].(string) < sorted[j]["name"].(string) })
			resp.Result = map[string]any{"tools": sorted}
		case "tools/call":
			resp.Result = handleToolCall(req.Params, outDir, statusFn)
		default:
			if isNotification {
				continue
			}
			resp.Error = &rpcError{-32601, "method not found: " + req.Method}
		}
		if isNotification {
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
}
