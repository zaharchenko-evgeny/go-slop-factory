package execplugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// ServerHandlers holds the Go implementations exposed by an external plugin binary via Serve.
// Populate whichever seams your plugin implements.
type ServerHandlers struct {
	Tracker     core.Tracker
	VCS         vcs.VCS
	Effect      core.EffectHandler
	Channel     notifications.Channel
	EventSource func(ctx context.Context, since time.Time) ([]core.Event, error)
}

type incomingRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// Serve runs a newline-delimited JSON-RPC 2.0 server loop over r/w for external Go plugins.
func Serve(ctx context.Context, r io.Reader, w io.Writer, h ServerHandlers) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(w)

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req incomingRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: err.Error()}})
			continue
		}
		res, err := dispatch(ctx, h, req.Method, req.Params)
		resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
		if err != nil {
			code := -32000
			var data json.RawMessage
			var pe *core.PreconditionError
			if errors.As(err, &pe) {
				code = rpcErrPrecondition
				data, _ = json.Marshal(pe)
			}
			resp.Error = &rpcError{Code: code, Message: err.Error(), Data: data}
		} else {
			raw, merr := json.Marshal(res)
			if merr != nil {
				resp.Error = &rpcError{Code: -32603, Message: merr.Error()}
			} else {
				resp.Result = raw
			}
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func dispatch(ctx context.Context, h ServerHandlers, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "tracker.read_task":
		if h.Tracker == nil {
			return nil, fmt.Errorf("tracker seam not implemented")
		}
		var p struct {
			Ref core.TaskRef `json:"ref"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.Tracker.ReadTask(ctx, p.Ref)

	case "tracker.list_active":
		if h.Tracker == nil {
			return nil, fmt.Errorf("tracker seam not implemented")
		}
		var p struct {
			Scope map[string]string `json:"scope"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.Tracker.ListActive(ctx, p.Scope)

	case "tracker.ensure_stages":
		if h.Tracker == nil {
			return nil, fmt.Errorf("tracker seam not implemented")
		}
		var p struct {
			Stages []string `json:"stages"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, h.Tracker.EnsureStages(ctx, p.Stages)

	case "tracker.apply":
		if h.Tracker == nil {
			return nil, fmt.Errorf("tracker seam not implemented")
		}
		var p struct {
			Effect core.Effect `json:"effect"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, h.Tracker.Apply(ctx, p.Effect)

	case "tracker.poll":
		if h.Tracker == nil {
			return nil, fmt.Errorf("tracker seam not implemented")
		}
		var p struct {
			Scope map[string]string `json:"scope"`
			Since time.Time         `json:"since"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.Tracker.Poll(ctx, p.Scope, p.Since)

	case "tracker.create_task":
		if h.Tracker == nil {
			return nil, fmt.Errorf("tracker seam not implemented")
		}
		tc, ok := h.Tracker.(core.TaskCreator)
		if !ok {
			return nil, fmt.Errorf("tracker does not support create_task")
		}
		var p struct {
			Spec core.NewTaskSpec `json:"spec"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return tc.CreateTask(ctx, p.Spec)

	case "event_source.poll":
		if h.EventSource == nil {
			return nil, fmt.Errorf("event_source seam not implemented")
		}
		var p struct {
			Since time.Time `json:"since"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.EventSource(ctx, p.Since)

	case "vcs.read_pr":
		if h.VCS == nil {
			return nil, fmt.Errorf("vcs seam not implemented")
		}
		var p struct {
			Repo   core.RepoSpec `json:"repo"`
			Branch string        `json:"branch"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return h.VCS.ReadPR(ctx, p.Repo, p.Branch)

	case "vcs.push_branch":
		if h.VCS == nil {
			return nil, fmt.Errorf("vcs seam not implemented")
		}
		var p struct {
			Worktree string `json:"worktree"`
			Branch   string `json:"branch"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		sha, err := h.VCS.PushBranch(ctx, p.Worktree, p.Branch)
		return map[string]string{"head_sha": sha}, err

	case "vcs.apply":
		if h.VCS == nil {
			return nil, fmt.Errorf("vcs seam not implemented")
		}
		var p struct {
			Effect core.Effect `json:"effect"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, h.VCS.Apply(ctx, p.Effect)

	case "effect.apply":
		if h.Effect == nil {
			return nil, fmt.Errorf("effect seam not implemented")
		}
		var p struct {
			Effect core.Effect `json:"effect"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, h.Effect.Apply(ctx, p.Effect)

	case "channel.send":
		if h.Channel == nil {
			return nil, fmt.Errorf("channel seam not implemented")
		}
		var p struct {
			Message notifications.Message `json:"message"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, h.Channel.Send(ctx, p.Message)

	default:
		return nil, fmt.Errorf("unknown method %q", method)
	}
}
