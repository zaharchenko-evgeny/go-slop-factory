package sandbox

import (
	"context"
	"io"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
)

// relay serves the socket hostSock of the run as sock inside its sandbox.
func (e *Executor) relay(id core.RunID, sandbox, hostSock, sock string) common.Relay {
	args := append([]string{"exec", "-i", sandbox}, common.RelayArgs(sock)...)
	return common.Relay{
		Executor: e.name, RunID: id, Sock: hostSock,
		Connect: func(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
			return e.stream(ctx, stdin, stdout, args...)
		},
	}
}

// stop cancels the run and waits for its relay.
func (r *execRun) stop() {
	r.mu.Lock()
	r.stopped = true
	unrelay := r.unrelay
	r.mu.Unlock()
	r.cancel()
	if unrelay != nil {
		unrelay()
	}
}
