package pod

import (
	"cmp"
	"context"
	"io"
	"log"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// relay serves the socket of the run inside the pod, at the same path, until ctx ends. It reconnects
// after a dropped stream; `factory` commands of the agent wait for the socket meanwhile.
func (e *Executor) relay(ctx context.Context, pod string, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) {
	run := runtimekit.ReadRunEnv(func(k string) string { return cmd.Env[k] })
	sock := cmp.Or(run.ReportSocket, run.AskSocket)
	if sock == "" {
		return
	}
	script := "#op:relay\n" + pathScript(ws, !e.hasTeamSetup() && e.cfg.FactoryImage != "") + "exec factory relay " + common.ShQuote(sock) + "\n"
	logged := false
	for {
		err := runtimekit.ServeRelay(ctx, sock, func(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
			_, err := e.run(ctx, e.execCall(pod, stdin, stdout, "sh", "-c", script))
			return err
		})
		if ctx.Err() != nil || kubekit.IsNotFound(err) {
			return
		}
		if !logged {
			logged = true
			log.Printf("pod executor %s: the relay of run %s stopped, its agent cannot report until it is back: %v", e.name, ws.RunID, err)
		}
		select {
		case <-time.After(e.retryDelay):
		case <-ctx.Done():
			return
		}
	}
}
