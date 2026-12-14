package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func (a *App) cmdMCP(ctx context.Context, dir string, args []string) error {
	dir = resolveRunDir(dir)
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	nodeName := fs.String("node", os.Getenv("FACTORY_NODE"), "workflow node name")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	cw, _ := a.tryCompileWorkflow(dir)
	tools := buildMCPTools(cw, *nodeName)
	statusFn := func() (any, error) {
		return map[string]any{
			"run_id": os.Getenv("FACTORY_RUN_ID"),
			"node":   *nodeName,
		}, nil
	}
	apply := func(ctx context.Context, rep core.OutcomeReport) error {
		o := &outcomeOpts{
			outcome: rep.Outcome, nodeName: cmp.Or(rep.Node, *nodeName), data: rep.Data,
			envName: os.Getenv("FACTORY_ENV"), taskArg: os.Getenv("FACTORY_TASK"),
			trackerName: os.Getenv("FACTORY_TRACKER"), launchStage: os.Getenv("FACTORY_STAGE"),
		}
		if o.data == nil {
			o.data = map[string]any{}
		}
		quiet := *a // stdout carries the JSON-RPC stream
		quiet.Stdout = io.Discard
		return quiet.reportOutcome(ctx, dir, "", cw, o, rep.Note, false)
	}
	return serveStdioMCP(ctx, a.Stdin, a.Stdout, apply, tools, statusFn)
}

// mcpApplyOutcome applies an outcome reported through the factory_outcome tool.
type mcpApplyOutcome func(context.Context, core.OutcomeReport) error

type mcpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpRPCError    `json:"error,omitempty"`
}

func argJSONSchema(in core.InputSpec) map[string]any {
	prop := map[string]any{}
	switch in.Type {
	case core.ArgInt:
		prop["type"] = "integer"
	case core.ArgBool:
		prop["type"] = "boolean"
	case core.ArgStringList:
		prop["type"] = "array"
		prop["items"] = map[string]any{"type": "string"}
	case core.ArgJSON:
		// Accept any JSON value (array or object).
	default:
		prop["type"] = "string"
	}
	if in.Description != "" {
		prop["description"] = in.Description
	}
	return prop
}

func buildMCPTools(cw *core.CompiledWorkflow, nodeName string) []map[string]any {
	outcomeProp := map[string]any{"type": "string", "description": "declared outcome name"}
	if cw != nil && nodeName != "" {
		if desc, err := core.DescribeNode(cw, nodeName); err == nil && len(desc.Outcomes) > 0 {
			enums := make([]string, len(desc.Outcomes))
			for i, o := range desc.Outcomes {
				enums[i] = o.Name
			}
			outcomeProp["enum"] = enums
		}
	}
	props := map[string]any{
		"node":    map[string]any{"type": "string", "description": "workflow node name"},
		"outcome": outcomeProp,
		"note":    map[string]any{"type": "string", "description": "optional note"},
	}
	for _, in := range core.DescribeInputs(cw, nodeName) {
		if _, exists := props[in.Field]; !exists {
			props[in.Field] = argJSONSchema(in)
		}
	}
	return []map[string]any{
		{
			"name":        "factory_outcome",
			"description": "Report the final outcome of this run. Applies it at once.",
			"inputSchema": map[string]any{
				"type":                 "object",
				"properties":           props,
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
}

func mcpToolText(text string, isErr bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isErr,
	}
}

func handleMCPToolCall(ctx context.Context, params json.RawMessage, apply mcpApplyOutcome, statusFn func() (any, error)) map[string]any {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return mcpToolText("invalid params: "+err.Error(), true)
	}
	switch p.Name {
	case "factory_outcome":
		var rep core.OutcomeReport
		if err := json.Unmarshal(p.Arguments, &rep); err != nil {
			return mcpToolText("invalid arguments: "+err.Error(), true)
		}
		if rep.Outcome == "" {
			return mcpToolText("outcome is required", true)
		}
		if err := apply(ctx, rep); err != nil {
			return mcpToolText(err.Error(), true)
		}
		return mcpToolText("outcome applied: "+rep.Outcome, false)
	case "factory_status":
		if statusFn == nil {
			return mcpToolText("status unavailable", true)
		}
		v, err := statusFn()
		if err != nil {
			return mcpToolText(err.Error(), true)
		}
		b, err := json.Marshal(v)
		if err != nil {
			return mcpToolText(err.Error(), true)
		}
		return mcpToolText(string(b), false)
	}
	return mcpToolText("unknown tool "+p.Name, true)
}

// serveStdioMCP serves a minimal MCP server over newline-delimited JSON-RPC 2.0
// until r hits EOF or ctx is cancelled.
func serveStdioMCP(ctx context.Context, r io.Reader, w io.Writer, apply mcpApplyOutcome, tools []map[string]any, statusFn func() (any, error)) error {
	if len(tools) == 0 {
		tools = buildMCPTools(nil, "")
	}
	done := make(chan struct{})
	defer close(done)
	lines := readMCPLines(r, done)
	enc := json.NewEncoder(w)
	for {
		var l mcpLine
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
		var req mcpRPCRequest
		if err := json.Unmarshal(l.b, &req); err != nil {
			if err := enc.Encode(mcpRPCResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &mcpRPCError{-32700, "parse error"}}); err != nil {
				return err
			}
			continue
		}
		if len(req.ID) == 0 {
			// A notification gets no reply, but its tool call still runs.
			mcpReply(ctx, req, apply, tools, statusFn)
			continue
		}
		if err := enc.Encode(mcpReply(ctx, req, apply, tools, statusFn)); err != nil {
			return err
		}
	}
}

// mcpLine is one input line, or the read error that ended the input.
type mcpLine struct {
	b   []byte
	err error
}

// readMCPLines reads r line by line in a goroutine. The channel closes at EOF, or when done closes.
func readMCPLines(r io.Reader, done <-chan struct{}) <-chan mcpLine {
	lines := make(chan mcpLine)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
		for sc.Scan() {
			b := append([]byte(nil), sc.Bytes()...)
			select {
			case lines <- mcpLine{b: b}:
			case <-done:
				return
			}
		}
		if err := sc.Err(); err != nil {
			select {
			case lines <- mcpLine{err: err}:
			case <-done:
			}
		}
	}()
	return lines
}

// mcpReply answers one request by method name.
func mcpReply(ctx context.Context, req mcpRPCRequest, apply mcpApplyOutcome, tools []map[string]any, statusFn func() (any, error)) mcpRPCResponse {
	resp := mcpRPCResponse{JSONRPC: "2.0", ID: req.ID}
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
		sorted := append([]map[string]any(nil), tools...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i]["name"].(string) < sorted[j]["name"].(string) })
		resp.Result = map[string]any{"tools": sorted}
	case "tools/call":
		resp.Result = handleMCPToolCall(ctx, req.Params, apply, statusFn)
	default:
		resp.Error = &mcpRPCError{-32601, "method not found: " + req.Method}
	}
	return resp
}
