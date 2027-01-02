package pod

import (
	"context"
	"io"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// relay serves the socket of the run inside the pod, at the same path, because the pod shares no
// directory with the driver.
func (e *Executor) relay(pod string, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) common.Relay {
	sock := common.RunSocket(cmd)
	script := "#op:relay\n" + pathScript(ws, !e.hasTeamSetup() && e.cfg.FactoryImage != "") + "exec factory relay " + common.ShQuote(sock) + "\n"
	return common.Relay{
		Executor: e.name, RunID: ws.RunID, Sock: sock, Retry: e.retryDelay, Gone: kubekit.IsNotFound,
		Connect: func(ctx context.Context, stdin io.Reader, stdout io.Writer) error {
			_, err := e.run(ctx, e.execCall(pod, stdin, stdout, "sh", "-c", script))
			return err
		},
	}
}
