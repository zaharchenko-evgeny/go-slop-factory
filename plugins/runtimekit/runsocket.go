package runtimekit

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// maxRunMessage caps one request or answer on the socket of a run.
const maxRunMessage = 8 << 20

// ReportPath is where the socket of a run takes the reports of its agent, and RecordPath is where it
// takes what the agent was told about each of them.
const (
	ReportPath = "/report"
	RecordPath = "/record"
)

// reportAnswer is what the driver made of a report.
type reportAnswer struct {
	Tick  *core.TickResult `json:"tick,omitempty"`
	Error string           `json:"error,omitempty"`
}

// ServeRun serves h on a Unix socket of one run until ctx ends or stop is called. Through it the
// commands of a running agent reach the driver, which holds the lock and the tokens of the task.
func ServeRun(ctx context.Context, dir string, h http.Handler) (sock string, stop func(), err error) {
	sock = filepath.Join(dir, "run.sock")
	// sun_path is capped at 104 bytes on macOS; fall back to TempDir when long.
	if dir == "" || len(sock) >= 95 {
		var b [6]byte
		_, _ = rand.Read(b[:])
		sock = filepath.Join(os.TempDir(), "frun-"+hex.EncodeToString(b[:])+".sock")
	}
	ln, err := listenRun(sock)
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second}
	var wg sync.WaitGroup
	wg.Go(func() { _ = srv.Serve(ln) })
	unwatch := context.AfterFunc(ctx, func() { _ = srv.Close() })
	return sock, func() {
		unwatch()
		_ = srv.Close()
		wg.Wait()
		_ = os.Remove(sock)
	}, nil
}

func listenRun(sock string) (net.Listener, error) {
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, fmt.Errorf("listen on run socket %s: %w", sock, err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("protect run socket: %w", err)
	}
	return ln, nil
}

// ReportHandler answers the reports SendReport posts with what handle made of them.
func ReportHandler(handle func(context.Context, RunReport) (*core.TickResult, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rep RunReport
		var ans reportAnswer
		err := json.NewDecoder(io.LimitReader(r.Body, maxRunMessage)).Decode(&rep)
		if err == nil {
			ans.Tick, err = handle(r.Context(), rep)
		}
		if err != nil {
			ans.Error = err.Error()
		}
		_ = json.NewEncoder(w).Encode(ans)
	})
}

// SendReport hands r to the driver of the run through its socket and returns what the driver applied.
func SendReport(ctx context.Context, sock string, r RunReport) (*core.TickResult, error) {
	return sendTo(ctx, sock, ReportPath, r)
}

func sendTo(ctx context.Context, sock, path string, r RunReport) (*core.TickResult, error) {
	var ans reportAnswer
	if err := PostRun(ctx, sock, path, r, &ans); err != nil {
		return nil, err
	}
	if ans.Error != "" {
		return ans.Tick, errors.New(ans.Error)
	}
	return ans.Tick, nil
}

// RecordHandler appends the reports SendRecord posts to the reports file at path.
func RecordHandler(path string) http.Handler {
	return ReportHandler(func(_ context.Context, r RunReport) (*core.TickResult, error) { return nil, AppendRunReport(path, r) })
}

// SendRecord is AppendRunReport for an agent that cannot write to the record of its run.
func SendRecord(ctx context.Context, sock string, r RunReport) error {
	_, err := sendTo(ctx, sock, RecordPath, r)
	return err
}

// PostRun posts in as JSON to path on the socket of a run and decodes the answer into out. It waits
// for a socket that does not listen yet, because a relay comes up beside the agent and reconnects.
func PostRun(ctx context.Context, sock, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	raw, err := postRunRaw(ctx, sock, path, body)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode the answer of the factory: %w", err)
	}
	return nil
}

func postRunRaw(ctx context.Context, sock, path string, body []byte) ([]byte, error) {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dialRun(ctx, sock) }}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://run"+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("reach the factory through %s: %w", sock, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRunMessage))
	if err != nil {
		return nil, fmt.Errorf("read the answer of the factory: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the factory answered %s: %s", resp.Status, bytes.TrimSpace(raw))
	}
	return raw, nil
}

func dialRun(ctx context.Context, sock string) (net.Conn, error) {
	for deadline := time.Now().Add(30 * time.Second); ; {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
		if err == nil || ctx.Err() != nil || time.Now().After(deadline) {
			return conn, err
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
		}
	}
}
