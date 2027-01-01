package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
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
	status := func() (any, error) {
		return map[string]any{
			"run_id": os.Getenv("FACTORY_RUN_ID"),
			"node":   *nodeName,
		}, nil
	}
	report := func(ctx context.Context, what, name string, rep core.OutcomeReport) (string, error) {
		o := &reportOpts{
			what: what, name: name, nodeName: cmp.Or(rep.Node, *nodeName), data: rep.Data,
			envName: os.Getenv("FACTORY_ENV"), taskArg: os.Getenv("FACTORY_TASK"),
			trackerName: os.Getenv("FACTORY_TRACKER"), launchStage: os.Getenv("FACTORY_STAGE"),
		}
		if o.data == nil {
			o.data = map[string]any{}
		}
		quiet := *a // stdout carries the JSON-RPC stream
		quiet.Stdout = io.Discard
		return quiet.report(ctx, dir, "", cw, o, rep.Note, false)
	}
	return serveStdioMCP(ctx, a.Stdin, a.Stdout, buildMCPTools(cw, *nodeName, report, status))
}

// mcpReport applies an outcome or an action reported through a tool and says what came of it.
type mcpReport func(ctx context.Context, what, name string, rep core.OutcomeReport) (string, error)

// mcpTool is one tool of the server: what tools/list shows and the function that answers a call.
type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`

	call func(ctx context.Context, arguments json.RawMessage) (string, error)
}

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

// buildMCPTools returns the tool that reports an outcome, one tool for each action of the node and the
// status tool.
func buildMCPTools(cw *core.CompiledWorkflow, nodeName string, report mcpReport, status func() (any, error)) []mcpTool {
	var desc core.NodeDescription
	if cw != nil && nodeName != "" {
		desc, _ = core.DescribeNode(cw, nodeName) // without a node the tools take any outcome
	}
	tools := []mcpTool{outcomeTool(cw, nodeName, desc.Outcomes, report)}
	for _, action := range desc.Actions {
		tools = append(tools, actionTool(action, report))
	}
	return append(tools, mcpTool{
		Name:        "factory_status",
		Description: "Return the current factory status for this run.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		call: func(context.Context, json.RawMessage) (string, error) {
			v, err := status()
			if err != nil {
				return "", err
			}
			b, err := json.Marshal(v)
			return string(b), err
		},
	})
}

func outcomeTool(cw *core.CompiledWorkflow, nodeName string, outcomes []core.OutcomeDescription, report mcpReport) mcpTool {
	name := map[string]any{"type": "string", "description": "declared outcome name"}
	if len(outcomes) > 0 {
		enums := make([]string, len(outcomes))
		for i, o := range outcomes {
			enums[i] = o.Name
		}
		name["enum"] = enums
	}
	props := inputProps(core.DescribeInputs(cw, nodeName), map[string]any{
		"node":    map[string]any{"type": "string", "description": "workflow node name"},
		"outcome": name,
		"note":    map[string]any{"type": "string", "description": "optional note"},
	})
	return mcpTool{
		Name:        "factory_outcome",
		Description: "Report the final outcome of this run. Applies it at once.",
		InputSchema: map[string]any{
			"type":                 "object",
			"properties":           props,
			"additionalProperties": true, // domain payload fields land flat in OutcomeReport.Data
			"required":             []string{"outcome"},
		},
		call: func(ctx context.Context, arguments json.RawMessage) (string, error) {
			rep, err := decodeReport(arguments)
			if err != nil {
				return "", err
			}
			if rep.Outcome == "" {
				return "", errors.New("outcome is required")
			}
			return report(ctx, reportOutcome, rep.Outcome, rep)
		},
	}
}

func actionTool(action core.OutcomeDescription, report mcpReport) mcpTool {
	required := make([]string, len(action.Inputs))
	for i, in := range action.Inputs {
		required[i] = in.Field
	}
	about := strings.TrimSpace(action.Description)
	if about == "" {
		about = fmt.Sprintf("Run the action %q of this node.", action.Name)
	}
	return mcpTool{
		Name:        "factory_do_" + action.Name,
		Description: about + " Applies at once, as often as you call it; the run goes on, so still report its outcome at the end.",
		InputSchema: map[string]any{"type": "object", "properties": inputProps(action.Inputs, map[string]any{}), "required": required},
		call: func(ctx context.Context, arguments json.RawMessage) (string, error) {
			rep, err := decodeReport(arguments)
			if err != nil {
				return "", err
			}
			return report(ctx, reportAction, action.Name, rep)
		},
	}
}

// inputProps adds the schema of inputs to props, which wins.
func inputProps(inputs []core.InputSpec, props map[string]any) map[string]any {
	for _, in := range inputs {
		if _, exists := props[in.Field]; !exists {
			props[in.Field] = argJSONSchema(in)
		}
	}
	return props
}

func decodeReport(arguments json.RawMessage) (core.OutcomeReport, error) {
	var rep core.OutcomeReport
	if len(arguments) == 0 {
		return rep, nil
	}
	if err := json.Unmarshal(arguments, &rep); err != nil {
		return rep, fmt.Errorf("invalid arguments: %w", err)
	}
	return rep, nil
}

func mcpToolText(text string, isErr bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isErr,
	}
}

func handleMCPToolCall(ctx context.Context, params json.RawMessage, tools []mcpTool) map[string]any {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return mcpToolText("invalid params: "+err.Error(), true)
	}
	for _, t := range tools {
		if t.Name != p.Name {
			continue
		}
		text, err := t.call(ctx, p.Arguments)
		if err != nil {
			return mcpToolText(err.Error(), true)
		}
		return mcpToolText(text, false)
	}
	return mcpToolText("unknown tool "+p.Name, true)
}

// serveStdioMCP serves a minimal MCP server over newline-delimited JSON-RPC 2.0
// until r hits EOF or ctx is cancelled.
func serveStdioMCP(ctx context.Context, r io.Reader, w io.Writer, tools []mcpTool) error {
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
			mcpReply(ctx, req, tools)
			continue
		}
		if err := enc.Encode(mcpReply(ctx, req, tools)); err != nil {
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
func mcpReply(ctx context.Context, req mcpRPCRequest, tools []mcpTool) mcpRPCResponse {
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
		sorted := slices.SortedFunc(slices.Values(tools), func(a, b mcpTool) int { return cmp.Compare(a.Name, b.Name) })
		resp.Result = map[string]any{"tools": sorted}
	case "tools/call":
		resp.Result = handleMCPToolCall(ctx, req.Params, tools)
	default:
		resp.Error = &mcpRPCError{-32601, "method not found: " + req.Method}
	}
	return resp
}
