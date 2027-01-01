package runtimekit

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// TrajectoryVersion is the version of the Agent Trajectory Interchange Format (ATIF, Harbor's format
// for agent runs) that Trajectory encodes to.
const TrajectoryVersion = "ATIF-v1.7"

// maxPlainOutput bounds the message made of an agent's plain-text output; the end is kept.
const maxPlainOutput = 64 << 10

// Trajectory is what an agent did in one run, step by step.
type Trajectory struct {
	SchemaVersion string             `json:"schema_version"`
	SessionID     string             `json:"session_id,omitempty"`
	Agent         TrajectoryAgent    `json:"agent"`
	Steps         []TrajectoryStep   `json:"steps"`
	FinalMetrics  *TrajectoryMetrics `json:"final_metrics,omitempty"`
	Extra         map[string]any     `json:"extra,omitempty"`
}

// TrajectoryAgent names the harness and the model of a run.
type TrajectoryAgent struct {
	Name      string `json:"name"`
	Version   string `json:"version"`
	ModelName string `json:"model_name,omitempty"`
}

// TrajectoryMetrics is the usage of a whole run. Prompt tokens are left out: harnesses disagree on
// whether they include the cached ones, which the format defines.
type TrajectoryMetrics struct {
	CompletionTokens int64   `json:"total_completion_tokens,omitempty"`
	CostUSD          float64 `json:"total_cost_usd,omitempty"`
	Steps            int     `json:"total_steps,omitempty"`
}

// TrajectoryStep is one message of the user or the agent, with the tool calls the agent made in it and
// what they returned.
type TrajectoryStep struct {
	ID          int                    `json:"step_id"`
	Timestamp   string                 `json:"timestamp,omitempty"`
	Source      string                 `json:"source"` // "user" or "agent"
	Message     string                 `json:"message"`
	Reasoning   string                 `json:"reasoning_content,omitempty"`
	ToolCalls   []TrajectoryToolCall   `json:"tool_calls,omitempty"`
	Observation *TrajectoryObservation `json:"observation,omitempty"`
}

// TrajectoryToolCall is one tool call of the agent.
type TrajectoryToolCall struct {
	ID        string         `json:"tool_call_id"`
	Name      string         `json:"function_name"`
	Arguments map[string]any `json:"arguments"`
}

// TrajectoryObservation holds the results of the tool calls of a step.
type TrajectoryObservation struct {
	Results []TrajectoryResult `json:"results"`
}

// TrajectoryResult is what one tool call returned.
type TrajectoryResult struct {
	CallID  string         `json:"source_call_id,omitempty"`
	Content string         `json:"content"`
	Extra   map[string]any `json:"extra,omitempty"`
}

// ReadTrajectory reads the steps of a run from its prompt and the output log of its harness: the event
// streams of claude, codex and pi, else the plain text as one step. Lines between the events, such as
// stderr, are dropped.
func ReadTrajectory(prompt string, log io.Reader) (Trajectory, error) {
	t := Trajectory{SchemaVersion: TrajectoryVersion, Agent: TrajectoryAgent{Version: "unknown"}}
	p := trajectoryReader{t: &t, calls: map[string]int{}, prompted: prompt != ""}
	if p.prompted {
		p.add(TrajectoryStep{Source: "user", Message: prompt})
	}
	before := len(t.Steps)
	var plain bytes.Buffer
	err := eachLine(log, func(line []byte) {
		var ev trajectoryEvent
		if trimmed := bytes.TrimSpace(line); bytes.HasPrefix(trimmed, []byte("{")) && json.Unmarshal(trimmed, &ev) == nil {
			p.event(ev)
		}
		if len(t.Steps) > before {
			return
		}
		plain.Write(line)
		if over := plain.Len() - 2*maxPlainOutput; over > 0 {
			plain.Next(over)
		}
	})
	if err != nil {
		return Trajectory{}, err
	}
	if text := strings.TrimSpace(plain.String()); len(t.Steps) == before && text != "" {
		if len(text) > maxPlainOutput {
			text = "... " + strings.ToValidUTF8(text[len(text)-maxPlainOutput:], "")
		}
		p.add(TrajectoryStep{Source: "agent", Message: text})
	}
	return t, nil
}

// trajectoryEvent is the union of the event envelopes of the harnesses.
type trajectoryEvent struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	Timestamp any    `json:"timestamp"`
	Model     string `json:"model"`
	Version   string `json:"claude_code_version"`
	Message   *struct {
		ID         string          `json:"id"`
		Role       string          `json:"role"`
		Model      string          `json:"model"`
		Content    json.RawMessage `json:"content"`
		ToolCallID string          `json:"toolCallId"` // pi: the call a toolResult message answers
		IsError    bool            `json:"isError"`
	} `json:"message"`
	Item map[string]any `json:"item"` // codex
}

// contentBlock is one block of a message: claude names a tool call tool_use, pi toolCall.
type contentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     map[string]any  `json:"input"`
	Arguments map[string]any  `json:"arguments"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type trajectoryReader struct {
	t       *Trajectory
	calls   map[string]int // tool call id -> index of its step
	message string         // id of the message the last step came from
	// prompted is true when the first step is the prompt, which some harnesses then echo.
	prompted bool
}

func (p *trajectoryReader) add(s TrajectoryStep) *TrajectoryStep {
	s.ID = len(p.t.Steps) + 1
	p.t.Steps = append(p.t.Steps, s)
	p.message = ""
	return &p.t.Steps[len(p.t.Steps)-1]
}

// event adds what ev tells to the trajectory.
func (p *trajectoryReader) event(ev trajectoryEvent) {
	switch {
	case ev.Type == "system" && ev.Subtype == "init":
		p.t.Agent.ModelName = firstNonEmpty(ev.Model, p.t.Agent.ModelName)
		p.t.Agent.Version = firstNonEmpty(ev.Version, p.t.Agent.Version)
	case ev.Type == "item.completed" && ev.Item != nil:
		p.codexItem(ev.Item)
	case ev.Message != nil && (ev.Type == "assistant" || ev.Type == "user" || ev.Type == "message_end"):
		p.messageEvent(ev)
	}
}

func (p *trajectoryReader) messageEvent(ev trajectoryEvent) {
	msg := ev.Message
	at, _ := ev.Timestamp.(string)
	blocks := contentBlocks(msg.Content)
	switch msg.Role {
	case "toolResult":
		p.result(msg.ToolCallID, blocksText(blocks), msg.IsError)
	case "user":
		for _, b := range blocks {
			if b.Type == "tool_result" {
				p.result(b.ToolUseID, blocksText(contentBlocks(b.Content)), b.IsError)
			}
		}
		echo := p.prompted && len(p.t.Steps) == 1
		if text := blocksText(blocks); text != "" && !echo {
			p.add(TrajectoryStep{Source: "user", Message: text, Timestamp: at})
		}
	case "assistant":
		p.t.Agent.ModelName = firstNonEmpty(p.t.Agent.ModelName, msg.Model)
		// claude sends every block of one message as an event of its own.
		var step *TrajectoryStep
		if msg.ID != "" && msg.ID == p.message {
			step = &p.t.Steps[len(p.t.Steps)-1]
		} else {
			step = p.add(TrajectoryStep{Source: "agent", Timestamp: at})
			p.message = msg.ID
		}
		p.fill(step, blocks)
	}
}

func (p *trajectoryReader) fill(step *TrajectoryStep, blocks []contentBlock) {
	step.Message = joinText(step.Message, blocksText(blocks))
	for _, b := range blocks {
		switch b.Type {
		case "thinking":
			step.Reasoning = joinText(step.Reasoning, b.Thinking)
		case "tool_use", "toolCall":
			args := b.Input
			if b.Type == "toolCall" {
				args = b.Arguments
			}
			p.call(step, b.ID, b.Name, args)
		}
	}
}

func (p *trajectoryReader) call(step *TrajectoryStep, id, name string, args map[string]any) {
	if args == nil {
		args = map[string]any{}
	}
	step.ToolCalls = append(step.ToolCalls, TrajectoryToolCall{ID: id, Name: name, Arguments: args})
	p.calls[id] = step.ID - 1
}

// result adds a tool result to the step that made the call; one without a call is dropped.
func (p *trajectoryReader) result(callID, text string, isError bool) {
	i, ok := p.calls[callID]
	if !ok {
		return
	}
	r := TrajectoryResult{CallID: callID, Content: text}
	if isError {
		r.Extra = map[string]any{"is_error": true}
	}
	step := &p.t.Steps[i]
	if step.Observation == nil {
		step.Observation = &TrajectoryObservation{}
	}
	step.Observation.Results = append(step.Observation.Results, r)
}

// codexItem adds one finished item of codex: a message, its reasoning, or a tool call with its result.
func (p *trajectoryReader) codexItem(item map[string]any) {
	str := func(k string) string { s, _ := item[k].(string); return s }
	kind := str("type")
	switch kind {
	case "", "error", "todo_list":
		return
	case "agent_message":
		p.add(TrajectoryStep{Source: "agent", Message: str("text")})
		return
	case "reasoning":
		p.add(TrajectoryStep{Source: "agent", Reasoning: str("text")})
		return
	}
	args := map[string]any{}
	for k, v := range item {
		switch k {
		case "id", "type", "status", "aggregated_output", "exit_code", "result", "error":
		default:
			args[k] = v
		}
	}
	step := p.add(TrajectoryStep{Source: "agent"})
	p.call(step, str("id"), kind, args)
	out := str("aggregated_output")
	for _, k := range []string{"result", "error"} {
		if v := item[k]; v != nil {
			if b, err := json.Marshal(v); err == nil {
				out = joinText(out, string(b))
			}
		}
	}
	code, _ := item["exit_code"].(float64)
	p.result(str("id"), out, code != 0 || str("status") == "failed")
}

// contentBlocks reads message content, which is a list of blocks or one string.
func contentBlocks(raw json.RawMessage) []contentBlock {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []contentBlock{{Type: "text", Text: text}}
	}
	var blocks []contentBlock
	_ = json.Unmarshal(raw, &blocks)
	return blocks
}

func blocksText(blocks []contentBlock) string {
	out := ""
	for _, b := range blocks {
		if b.Type == "text" {
			out = joinText(out, b.Text)
		}
	}
	return out
}

func joinText(a, b string) string {
	if a == "" || strings.TrimSpace(b) == "" {
		return a + b
	}
	return a + "\n" + b
}
