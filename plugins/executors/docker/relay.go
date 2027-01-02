package docker

import (
	"context"
	"io"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
)

// startRelay serves the socket hostSock of the run as sock inside its running container.
func (e *Executor) startRelay(ctx context.Context, id core.RunID, hostSock, sock string) {
	args := append([]string{"exec", "-i", e.Target(id)}, common.RelayArgs(sock)...)
	stop := common.Relay{
		Executor: e.name, RunID: id, Sock: hostSock, Gone: isStopped,
		Connect: func(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
			return e.stream(ctx, stdin, stdout, args...)
		},
	}.Start(context.WithoutCancel(ctx))
	e.mu.Lock()
	e.relays[id] = stop
	e.mu.Unlock()
}

func (e *Executor) stopRelay(id core.RunID) {
	e.mu.Lock()
	stop := e.relays[id]
	delete(e.relays, id)
	e.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// isStopped reports that the container ended; "no such" alone also names a missing file in it.
func isStopped(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "no such container") || strings.Contains(m, "is not running")
}
