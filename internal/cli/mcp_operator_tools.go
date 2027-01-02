package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
)

// operatorTool decodes the arguments strictly, so that a misspelled one is not dropped in silence.
func operatorTool[T any](name, description string, props map[string]any, required []string, call func(context.Context, T) (any, error)) mcpTool {
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return mcpTool{Name: name, Description: description, InputSchema: schema, async: true,
		call: func(ctx context.Context, arguments json.RawMessage) (string, error) {
			var in T
			if len(arguments) > 0 {
				dec := json.NewDecoder(bytes.NewReader(arguments))
				dec.DisallowUnknownFields()
				if err := dec.Decode(&in); err != nil {
					return "", fmt.Errorf("invalid arguments: %w", err)
				}
			}
			out, err := call(ctx, in)
			if err != nil {
				return "", err
			}
			b, err := json.Marshal(out)
			return string(b), err
		},
	}
}

func (o *operator) tools() []mcpTool {
	typed := func(kind, about string) map[string]any { return map[string]any{"type": kind, "description": about} }
	str := func(about string) map[string]any { return typed("string", about) }
	factory := str("name from list_factories; may be left out when there is only one")
	ref := str("ref of the task, such as local:T-1")
	return []mcpTool{
		operatorTool("list_factories", "List the factories: what each is for, whether it runs, its environments and stages. Use it to choose where a task goes.",
			map[string]any{}, nil, o.listFactories),
		operatorTool("list_tasks", "List the open tasks with their stage and what each waits for. waiting_on.who is person, agent, factory or condition.",
			map[string]any{"factory": str("only this factory")}, nil, o.listTasks),
		operatorTool("show_task", "Show one task in full: text, comments, runs, pull request, blockers. Works for a finished task, too.",
			map[string]any{"factory": factory, "ref": ref}, []string{"ref"}, o.showTask),
		operatorTool("submit_tasks", "Put one or more new tasks into the tracker of a factory, which picks them up by itself. Keep the words of the person.",
			map[string]any{"factory": factory, "environment": str("needed when the factory has several"), "tasks": map[string]any{
				"type": "array", "minItems": 1, "items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"title"}, "properties": map[string]any{
					"title": str("short title"),
					"body":  str("what the person asked for, in their words"),
					"stage": str("leave it out to start at entry_stage"),
					"key":   str("a name of your own, so that another task of this call can be blocked by it"),
					"blocked_by": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
						"description": "keys of this call or refs of the same tracker that have to close first"},
				}},
			}}, []string{"tasks"}, o.submitTasks),
		operatorTool("reply_to_task", "Send the answer of the person to a task that waits for them. Send only what they said. When it decides something, such as a merge, they confirm it in a dialog first.",
			map[string]any{"factory": factory, "ref": ref, "decision": str("when waiting_on has replies: the one they chose"),
				"text": str("the comment that others read under their name: their answer as they would write it to a colleague, in their words and language, such as \"Checked the invoices, go ahead.\" No label, no step name, no \"the user says\"")},
			[]string{"ref", "text"}, o.replyToTask),
		operatorTool("move_task", "Move a task to another stage when the person asks for it. They confirm it in a dialog first.",
			map[string]any{"factory": factory, "ref": ref, "stage": str("stage from list_factories")}, []string{"ref", "stage"}, o.moveTask),
		operatorTool("watch", "Wait until something needs the person: a question, a finished or late task, a factory that failed or stopped. Returns at once when that is already so and was not reported yet.",
			map[string]any{"minutes": typed("integer", fmt.Sprintf("how long to wait, %d by default, at most %d", operatorWatchMinutes, operatorWatchMaxMinutes)),
				"everything": typed("boolean", "also report new tasks and every move")}, nil, o.watch),
		operatorTool("control_factory", "Start, stop, halt or resume a factory when the person asks for it. They confirm it in a dialog first.",
			map[string]any{"factory": factory, "action": map[string]any{"type": "string", "enum": []string{"start", "stop", "halt", "resume"}}, "reason": str("why it is halted")},
			[]string{"action"}, o.controlFactory),
	}
}
