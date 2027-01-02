package common

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"log"
	"maps"
	"os/exec"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Relay carries the socket of a run into its target, where `factory relay` listens in its place.
type Relay struct {
	Executor string // named in the log
	RunID    core.RunID
	Sock     string        // the socket on this host
	Retry    time.Duration // pause before a dropped stream is opened again; 0 is a second
	// Connect runs `factory relay` in the target with the given streams until either side ends.
	Connect func(ctx context.Context, stdin io.Reader, stdout io.Writer) error
	// Gone tells that the target is no more, so there is nothing to reconnect to. Nil never does.
	Gone func(error) bool
}

// RunSocket is the socket cmd reports and asks through, or "" when the driver serves none.
func RunSocket(cmd runtimekit.AgentCmd) string {
	run := runtimekit.ReadRunEnv(func(k string) string { return cmd.Env[k] })
	return cmp.Or(run.ReportSocket, run.AskSocket)
}

// RelocateRunSocket points cmd at a socket of its own in a target that mounts the directory of the
// driver's socket: a relay listening at the same path would delete that one.
func RelocateRunSocket(cmd runtimekit.AgentCmd, id core.RunID) (_ runtimekit.AgentCmd, target string) {
	target = "/tmp/factory-" + Sanitize(string(id)) + ".sock"
	cmd.Env = maps.Clone(cmd.Env)
	for _, k := range []string{runtimekit.EnvReportSocket, runtimekit.EnvAskSocket} {
		if cmd.Env[k] != "" {
			cmd.Env[k] = target
		}
	}
	return cmd, target
}

// Start serves the relay until ctx ends, the target is gone or stop is called, and reconnects after a
// dropped stream; `factory` commands of the agent wait for the socket meanwhile. stop returns when the
// relay has ended.
func (r Relay) Start(ctx context.Context) (stop func()) {
	if r.Sock == "" {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.serve(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}

func (r Relay) serve(ctx context.Context) {
	logged := false
	for {
		err := runtimekit.ServeRelay(ctx, r.Sock, r.Connect)
		if ctx.Err() != nil || (r.Gone != nil && r.Gone(err)) {
			return
		}
		select {
		case <-time.After(cmp.Or(r.Retry, time.Second)):
		case <-ctx.Done():
			return // the run ended, and its target with it
		}
		if !logged {
			logged = true
			log.Printf("executor %s: the relay of run %s stopped, its agent cannot report until it is back: %v", r.Executor, r.RunID, err)
		}
	}
}

// StreamRunner runs a CLI with args between stdin and stdout. Tests inject a fake.
type StreamRunner func(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error

// StreamCLI runs the host command bin.
func StreamCLI(bin string) StreamRunner {
	return func(ctx context.Context, stdin io.Reader, stdout io.Writer, args ...string) error {
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.WaitDelay = time.Second // a child the command leaves behind may hold stdout open
		var errb bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &errb
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s %s: %w: %s", bin, args[0], err, bytes.TrimSpace(errb.Bytes()))
		}
		return nil
	}
}

// RelayArgs is the command of a relay that listens on sock in a target with the engine mounted.
func RelayArgs(sock string) []string { return []string{EngineBinPath, "relay", sock} }
