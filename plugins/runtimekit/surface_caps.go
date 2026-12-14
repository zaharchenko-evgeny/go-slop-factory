package runtimekit

import (
	"context"
	"io"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// The optional Surface capabilities below are discovered by hosts only; core calls none of them.

// RunStatsSurface opens the usage provider for a surface. A supplied journal is borrowed.
type RunStatsSurface interface {
	OpenRunStats(context.Context, *core.CompiledWorkflow, core.DeliveryJournal) (core.RunStatsProvider, io.Closer, error)
}

// EnvSupplyingSurface is optionally implemented by a Surface that reaches agents without a local
// export: it injects the value of a provided_by env spec itself, and it deploys through the local gh
// login rather than a GH_TOKEN the deployer exported. A surface without it needs the export.
type EnvSupplyingSurface interface {
	SuppliesEnv() bool
}

// RemoteSurface is optionally implemented by a Surface whose journal, task locks, and executor live
// elsewhere. Forward runs the factory CLI next to them. It reports forwarded false when this process is
// already there, and the CLI then runs the command itself.
type RemoteSurface interface {
	Forward(ctx context.Context, def core.Definition, req ForwardRequest) (exit int, forwarded bool, err error)
}

// ForwardRequest is one CLI invocation to run where the surface's state lives.
type ForwardRequest struct {
	// Args are --json when set, then the subcommand and its arguments; the surface adds -C and --surface
	// itself. Laptop file arguments are already expanded: the remote side cannot read them.
	Args           []string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	TTY            bool
}

// RemoteUISurface is optionally implemented by a RemoteSurface that runs the progress UI next to its
// state. ServeUI makes that UI reachable at addr (host:port) on this machine and blocks until ctx ends,
// writing the tool's own progress lines to out. It reports served false inside the surface's own pod,
// where the CLI serves the UI itself.
type RemoteUISurface interface {
	ServeUI(ctx context.Context, def core.Definition, addr string, out io.Writer) (served bool, err error)
}
