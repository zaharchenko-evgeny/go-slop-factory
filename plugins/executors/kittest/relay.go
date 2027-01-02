package kittest

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// RelayAgent is the binary of the run RunRelay starts. The backend of the executor must keep it running
// until its context ends.
const RelayAgent = "relayed-agent"

// RelayBackend stands in for `docker exec -i` and the like: it runs the relay of the target here. The
// first stream drops at once.
type RelayBackend struct {
	calls atomic.Int32
	sock  atomic.Value
	args  atomic.Value
}

// Stream is a common.StreamRunner.
func (b *RelayBackend) Stream(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
	if b.calls.Add(1) == 1 {
		return errors.New("dropped")
	}
	b.args.Store(strings.Join(args, " "))
	b.sock.Store(args[len(args)-1])
	return runtimekit.RunRelay(ctx, args[len(args)-1], stdin, stdout)
}

// RunRelay checks that the agent of ex, whose target mounts the config dir of the run, reaches the
// driver through a socket of its own, and that the relay ends with the run. It returns the command line
// of the relay.
func RunRelay(t *testing.T, ex runtimekit.Executor, spec runtimekit.WorkspaceSpec, b *RelayBackend) string {
	t.Helper()
	ctx := t.Context()
	var got runtimekit.RunReport
	host, stop, err := runtimekit.ServeRun(ctx, "", runtimekit.ReportHandler(func(_ context.Context, r runtimekit.RunReport) (*core.TickResult, error) {
		got = r
		return &core.TickResult{Applied: 2}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ws, err := ex.Prepare(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	cmd := runtimekit.AgentCmd{Binary: RelayAgent, Env: map[string]string{runtimekit.EnvReportSocket: host, runtimekit.EnvAskSocket: host}}
	if _, err := ex.Start(ctx, ws, cmd); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ex.Teardown(context.WithoutCancel(ctx), ws.RunID) }()
	if cmd.Env[runtimekit.EnvReportSocket] != host {
		t.Fatal("Start changed the environment of its caller")
	}
	env := agentEnvFile(t, ws.ConfigDir)
	for deadline := time.Now().Add(10 * time.Second); b.sock.Load() == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the relay did not come back after a dropped stream")
		}
	}
	sock := b.sock.Load().(string)
	if sock == host || strings.Count(env, sock) != 2 || strings.Contains(env, host) {
		t.Fatalf("the relay listens on %s, the driver on %s, and the agent got %s", sock, host, env)
	}
	tick, err := runtimekit.SendReport(ctx, sock, runtimekit.RunReport{Kind: runtimekit.ReportOutcome, Name: "done"})
	if err != nil || tick.Applied != 2 || got.Name != "done" {
		t.Fatalf("tick = %+v, err = %v, the driver got %+v", tick, err, got)
	}
	if err := ex.Stop(ctx, ws.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the relay outlived its run: %v", err)
	}
	return b.args.Load().(string)
}

// agentEnvFile reads the env file the executor wrote for the agent.
func agentEnvFile(t *testing.T, dir string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*env*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("env files of the agent = %v, %v", files, err)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
