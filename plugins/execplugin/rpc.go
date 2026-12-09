// Package execplugin provides a language-agnostic stdio JSON-RPC 2.0 adapter
// behind the existing core interfaces (Tracker, VCS, EffectHandler,
// notifications.Channel, and EventSource). Any executable in any language can plug into
// go-slop-factory without recompiling the binary or requiring CGO/gRPC.
package execplugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

const (
	defaultTimeout     = 30 * time.Second
	rpcErrPrecondition = -32001
)

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// Config configures one external stdio JSON-RPC plugin subprocess.
type Config struct {
	Command string
	Args    []string
	Env     []string
	Dir     string
	Timeout time.Duration
}

// Client manages a persistent child process speaking newline-delimited JSON-RPC 2.0 over stdio.
// The child starts lazily on the first Call and is restarted cleanly after a crash or timeout.
type Client struct {
	cfg Config

	mu         sync.Mutex
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdout     *bufio.Reader
	stdoutPipe io.Closer // the pipe under stdout; a child of the process may still hold its write end after a kill
	stderr     *cappedBuffer
	nextID     int64
}

// NewClient constructs a lazy stdio JSON-RPC client for cfg.
func NewClient(cfg Config) (*Client, error) {
	if cfg.Command == "" {
		return nil, errors.New("execplugin: command is required")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	return &Client{cfg: cfg}, nil
}

// newPipeClient constructs a Client backed by an existing pipe/stream pair (used in tests).
func newPipeClient(r io.Reader, w io.WriteCloser) *Client {
	pipeCloser, _ := r.(io.Closer)
	if pipeCloser == nil {
		pipeCloser = io.NopCloser(r)
	}
	return &Client{
		cfg:        Config{Command: "pipe", Timeout: defaultTimeout},
		stdin:      w,
		stdout:     bufio.NewReaderSize(r, 64*1024),
		stdoutPipe: pipeCloser,
		stderr:     &cappedBuffer{max: 4096},
	}
}

// Call invokes one JSON-RPC method on the subprocess and decodes result into out (if non-nil).
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("execplugin %s (%s): %w", c.cfg.Command, method, err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.ensureStartedLocked(); err != nil {
		return err
	}

	c.nextID++
	reqID := c.nextID
	line, err := json.Marshal(rpcRequest{
		JSONRPC: "2.0",
		ID:      reqID,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return fmt.Errorf("execplugin encode %s: %w", method, err)
	}
	line = append(line, '\n')

	callCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()

	type readResult struct {
		raw []byte
		err error
	}
	stdin, stdout, stdoutPipe := c.stdin, c.stdout, c.stdoutPipe
	done := make(chan readResult, 1)
	go func() {
		if _, werr := stdin.Write(line); werr != nil {
			done <- readResult{err: werr}
			return
		}
		raw, rerr := stdout.ReadBytes('\n')
		done <- readResult{raw: raw, err: rerr}
	}()

	var res readResult
	select {
	case <-callCtx.Done():
		// Unblock the I/O goroutine and let it finish before resetLocked waits on the process,
		// because exec.Cmd.Wait must not run while a read of its stdout is in flight.
		_ = stdin.Close()
		c.killLocked()
		_ = stdoutPipe.Close()
		<-done
		stderrMsg := c.stderr.String()
		c.resetLocked()
		if stderrMsg != "" {
			return fmt.Errorf("execplugin %s (%s): %w (stderr: %s)", c.cfg.Command, method, callCtx.Err(), stderrMsg)
		}
		return fmt.Errorf("execplugin %s (%s): %w", c.cfg.Command, method, callCtx.Err())
	case res = <-done:
	}

	if res.err != nil {
		stderrMsg := c.stderr.String()
		c.resetLocked()
		if stderrMsg != "" {
			return fmt.Errorf("execplugin %s (%s): %w (stderr: %s)", c.cfg.Command, method, res.err, stderrMsg)
		}
		return fmt.Errorf("execplugin %s (%s): %w", c.cfg.Command, method, res.err)
	}

	var resp rpcResponse
	if err := json.Unmarshal(bytes.TrimSpace(res.raw), &resp); err != nil {
		c.resetLocked()
		return fmt.Errorf("execplugin %s (%s): invalid JSON-RPC response: %w", c.cfg.Command, method, err)
	}
	if resp.ID != reqID {
		c.resetLocked()
		return fmt.Errorf("execplugin %s (%s): mismatched response id %d (want %d)", c.cfg.Command, method, resp.ID, reqID)
	}
	if resp.Error != nil {
		if resp.Error.Code == rpcErrPrecondition {
			var pe core.PreconditionError
			if len(resp.Error.Data) > 0 && json.Unmarshal(resp.Error.Data, &pe) == nil {
				return &pe
			}
			return &core.PreconditionError{EffectKey: resp.Error.Message}
		}
		return fmt.Errorf("execplugin %s (%s): rpc error %d: %s", c.cfg.Command, method, resp.Error.Code, resp.Error.Message)
	}
	if out != nil && len(resp.Result) > 0 && string(resp.Result) != "null" {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("execplugin %s (%s): decode result: %w", c.cfg.Command, method, err)
		}
	}
	return nil
}

// Close terminates the underlying subprocess if running.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetLocked()
	return nil
}

func (c *Client) ensureStartedLocked() error {
	if c.cmd != nil || (c.stdin != nil && c.stdout != nil) {
		return nil
	}
	cmd := exec.Command(c.cfg.Command, c.cfg.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if c.cfg.Dir != "" {
		cmd.Dir = c.cfg.Dir
	}
	if len(c.cfg.Env) > 0 {
		cmd.Env = append(os.Environ(), c.cfg.Env...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("execplugin stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("execplugin stdout pipe: %w", err)
	}
	stderr := &cappedBuffer{max: 4096}
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second // a child of the process may hold stderr open after a kill
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("execplugin start %q: %w", c.cfg.Command, err)
	}
	c.cmd = cmd
	c.stdin = stdin
	c.stdout = bufio.NewReaderSize(stdout, 64*1024)
	c.stdoutPipe = stdout
	c.stderr = stderr
	return nil
}

func (c *Client) killLocked() {
	if c.cmd != nil && c.cmd.Process != nil {
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
		_ = c.cmd.Process.Kill()
	}
}

func (c *Client) resetLocked() {
	if c.stdin != nil {
		_ = c.stdin.Close()
		c.stdin = nil
	}
	if c.cmd != nil {
		c.killLocked()
		_ = c.cmd.Wait()
		c.cmd = nil
	}
	c.stdout = nil
	c.stdoutPipe = nil
}

type cappedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(bytes.TrimSpace(b.buf.Bytes()))
}
