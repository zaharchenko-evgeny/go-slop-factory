package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func (a *App) cmdMCP(ctx context.Context, c invocation) error {
	dir, args := resolveRunDir(c.dir), c.args
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	nodeName := fs.String("node", os.Getenv("FACTORY_NODE"), "workflow node name")
	operator := fs.Bool("operator", false, "serve tools to submit, watch and answer tasks of the registered factories, for the agent a person talks to")
	var only stringSliceFlag
	fs.Var(&only, "only", "with --operator: only these registered factories (repeatable or comma-separated)")
	cursor := fs.String("cursor", "operator", "with --operator: the saved position of its watch")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if *operator {
		return a.serveOperator(ctx, c, only, *cursor)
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
	// async lets the server read on while the call runs: for one that waits or asks the person.
	async bool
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
