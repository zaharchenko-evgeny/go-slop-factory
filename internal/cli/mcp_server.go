package cli

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// mcpProtocols are the protocol versions that the server speaks, the newest first.
var mcpProtocols = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// errNoElicitation means that the client cannot show a question of the server to the person.
var errNoElicitation = errors.New("this client cannot ask the person to confirm")

// mcpMessage is any message of the client: a request, a notification or the answer to a request of ours.
type mcpMessage struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *mcpRPCError    `json:"error,omitempty"`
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

// mcpServer is a minimal MCP server over newline-delimited JSON-RPC 2.0.
type mcpServer struct {
	tools        []mcpTool
	instructions string // what the client tells its model about the server

	calls sync.WaitGroup

	mu      sync.Mutex // guards what follows
	enc     *json.Encoder
	elicits bool
	asked   int
	answers map[string]chan mcpMessage    // requests of ours by ID
	running map[string]context.CancelFunc // async calls by the ID of the client
}

func serveStdioMCP(ctx context.Context, r io.Reader, w io.Writer, tools []mcpTool) error {
	return (&mcpServer{tools: tools}).serve(ctx, r, w)
}

// serve answers until r hits EOF or ctx is cancelled. Calls that still run are cancelled then.
func (s *mcpServer) serve(ctx context.Context, r io.Reader, w io.Writer) error {
	s.enc, s.answers, s.running = json.NewEncoder(w), map[string]chan mcpMessage{}, map[string]context.CancelFunc{}
	callCtx, cancel := context.WithCancel(ctx)
	defer s.calls.Wait()
	defer cancel()
	done := make(chan struct{})
	defer close(done)
	lines := readMCPLines(r, done)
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
		var m mcpMessage
		if err := json.Unmarshal(l.b, &m); err != nil {
			if err := s.send(mcpRPCResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &mcpRPCError{-32700, "parse error"}}); err != nil {
				return err
			}
			continue
		}
		if err := s.handle(callCtx, m); err != nil {
			return err
		}
	}
}

func (s *mcpServer) send(v any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enc.Encode(v)
}

func (s *mcpServer) handle(ctx context.Context, m mcpMessage) error {
	if m.Method == "" { // the answer to a request of ours
		s.mu.Lock()
		answer := s.answers[string(m.ID)]
		delete(s.answers, string(m.ID))
		s.mu.Unlock()
		if answer != nil {
			answer <- m
		}
		return nil
	}
	if m.Method == "notifications/cancelled" {
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(m.Params, &p) == nil {
			s.mu.Lock()
			if stop := s.running[string(p.RequestID)]; stop != nil {
				stop()
			}
			s.mu.Unlock()
		}
		return nil
	}
	if m.Method == "tools/call" && len(m.ID) > 0 && s.isAsync(m.Params) {
		s.start(ctx, m)
		return nil
	}
	resp := s.reply(ctx, m)
	if len(m.ID) == 0 { // a notification gets no reply, but its tool call still runs
		return nil
	}
	return s.send(resp)
}

func (s *mcpServer) isAsync(params json.RawMessage) bool {
	var p struct {
		Name string `json:"name"`
	}
	return json.Unmarshal(params, &p) == nil && slices.ContainsFunc(s.tools, func(t mcpTool) bool { return t.async && t.Name == p.Name })
}

// start runs a tool call beside the read loop.
func (s *mcpServer) start(ctx context.Context, m mcpMessage) {
	ctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.running[string(m.ID)] = cancel
	s.mu.Unlock()
	s.calls.Go(func() {
		defer cancel()
		resp := s.reply(ctx, m)
		s.mu.Lock()
		delete(s.running, string(m.ID))
		s.mu.Unlock()
		if ctx.Err() == nil { // the client expects no answer to a cancelled call
			s.send(resp) // a client that is gone ends the read loop
		}
	})
}

// confirm shows message to the person and reports whether they accept it. The model has no part in it.
func (s *mcpServer) confirm(ctx context.Context, message string) (bool, error) {
	answer := make(chan mcpMessage, 1)
	s.mu.Lock()
	if !s.elicits {
		s.mu.Unlock()
		return false, errNoElicitation
	}
	s.asked++
	id := strconv.Quote("confirm-" + strconv.Itoa(s.asked))
	s.answers[id] = answer
	err := s.enc.Encode(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "method": "elicitation/create", "params": map[string]any{
		"message":         message,
		"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
	}})
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.answers, id)
		s.mu.Unlock()
	}()
	if err != nil {
		return false, err
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case m := <-answer:
		if m.Error != nil {
			return false, fmt.Errorf("ask the person to confirm: %s", m.Error.Message)
		}
		var res struct {
			Action string `json:"action"`
		}
		if err := json.Unmarshal(m.Result, &res); err != nil {
			return false, fmt.Errorf("read the confirmation: %w", err)
		}
		return res.Action == "accept", nil
	}
}

// reply answers one request by method name.
func (s *mcpServer) reply(ctx context.Context, m mcpMessage) mcpRPCResponse {
	resp := mcpRPCResponse{JSONRPC: "2.0", ID: m.ID}
	switch m.Method {
	case "initialize":
		resp.Result = s.initialize(m.Params)
	case "ping":
		resp.Result = map[string]any{}
	case "tools/list":
		sorted := slices.SortedFunc(slices.Values(s.tools), func(a, b mcpTool) int { return cmp.Compare(a.Name, b.Name) })
		resp.Result = map[string]any{"tools": sorted}
	case "tools/call":
		resp.Result = handleMCPToolCall(ctx, m.Params, s.tools)
	default:
		resp.Error = &mcpRPCError{-32601, "method not found: " + m.Method}
	}
	return resp
}

func (s *mcpServer) initialize(params json.RawMessage) map[string]any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Elicitation map[string]json.RawMessage `json:"elicitation"`
		} `json:"capabilities"`
	}
	_ = json.Unmarshal(params, &p) // a client that says nothing gets the newest version and no questions
	if !slices.Contains(mcpProtocols, p.ProtocolVersion) {
		p.ProtocolVersion = mcpProtocols[0]
	}
	_, form := p.Capabilities.Elicitation["form"]
	s.mu.Lock()
	// Empty capabilities mean forms, which is all there was in the first version of the feature.
	s.elicits = form || p.Capabilities.Elicitation != nil && len(p.Capabilities.Elicitation) == 0
	s.mu.Unlock()
	out := map[string]any{
		"protocolVersion": p.ProtocolVersion,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": "factory", "version": "1"},
	}
	if s.instructions != "" {
		out["instructions"] = s.instructions
	}
	return out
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
