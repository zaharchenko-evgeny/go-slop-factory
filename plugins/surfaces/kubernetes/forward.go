package kubernetes

import (
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

var (
	_ runtimekit.RemoteSurface   = (*Surface)(nil)
	_ runtimekit.RemoteUISurface = (*Surface)(nil)
)

// execArgs is the kubectl line that runs one factory command in the orchestrator container, against
// the deployed definition and under this surface's own name.
func (s *Surface) execArgs(def core.Definition, stdin, tty bool, factoryArgs []string) []string {
	args := append(s.scope(), "exec")
	if stdin {
		args = append(args, "-i")
	}
	if tty {
		args = append(args, "-t")
	}
	args = append(args, PodName(def.Factory.Name), "-c", ContainerName, "--",
		"factory", "-C", kubekit.DefinitionDir, "--surface", s.name)
	return append(args, factoryArgs...)
}

// Forward runs the factory CLI in the orchestrator pod, where the journal, task locks and executor
// are. It runs nothing and reports forwarded false inside that pod, where the CLI runs the command
// itself.
func (s *Surface) Forward(ctx context.Context, def core.Definition, req runtimekit.ForwardRequest) (int, bool, error) {
	if s.inOwnPod(def) {
		return 0, false, nil
	}
	if err := s.requireReady(ctx, def); err != nil {
		return 0, true, err
	}
	res, err := s.kube(ctx, kubekit.Call{
		Args:  s.execArgs(def, true, req.TTY, req.Args),
		Stdin: req.Stdin, Stdout: req.Stdout, Stderr: req.Stderr,
	})
	if err != nil && res.Code > 0 {
		return res.Code, true, nil // kubectl exec exits with the remote command's code
	}
	return 0, true, err
}

// requireReady fails with the way out when the orchestrator container is not running.
func (s *Surface) requireReady(ctx context.Context, def core.Definition) error {
	pod := PodName(def.Factory.Name)
	res, err := s.kubectl(ctx, nil, "get", "pod", pod, "-o",
		fmt.Sprintf(`jsonpath={.status.containerStatuses[?(@.name=="%s")].ready}`, ContainerName))
	if err != nil && !kubekit.IsNotFound(err) {
		return err
	}
	if err != nil || strings.TrimSpace(res.Stdout) != "true" {
		return fmt.Errorf("surface %q: the orchestrator pod %s/%s is not running; run `factory --surface %s start` first",
			s.name, s.cfg.Namespace, pod, s.name)
	}
	return nil
}

// ServeUI forwards addr on this machine to the read-only UI container of the orchestrator pod.
func (s *Surface) ServeUI(ctx context.Context, def core.Definition, addr string, out io.Writer) (bool, error) {
	if s.inOwnPod(def) {
		return false, nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return true, fmt.Errorf("ui address %q: %w", addr, err)
	}
	if err := s.requireReady(ctx, def); err != nil {
		return true, err
	}
	fmt.Fprintf(out, "serving progress UI at http://%s (forwarded from %s)\n", addr, PodName(def.Factory.Name))
	_, err = s.kube(ctx, kubekit.Call{
		Args:   append(s.scope(), "port-forward", "--address", host, "pod/"+PodName(def.Factory.Name), port+":"+strconv.Itoa(UIPort)),
		Stdout: out, Stderr: out,
	})
	if ctx.Err() != nil {
		return true, nil // stopped by the operator
	}
	return true, err
}
