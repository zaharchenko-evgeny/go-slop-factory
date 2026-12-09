package cli

import (
	"fmt"
	"io"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
)

// ExitIneligible is returned by `factory begin` when the gate rejects the node on fresh facts.
const ExitIneligible = 10

// ExitError carries an explicit process exit code.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("exit %d", e.Code)
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }

// App holds CLI I/O streams and the plugin registry.
type App struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	Reg    *core.Registry
}

// NewApp creates an App wired with all built-in plugins, then the extra plugins in order.
func NewApp(stdin io.Reader, stdout, stderr io.Writer, extra ...core.Plugin) (*App, error) {
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		return nil, err
	}
	for _, p := range extra {
		if err := reg.Register(p); err != nil {
			return nil, err
		}
	}
	return &App{Stdin: stdin, Stdout: stdout, Stderr: stderr, Reg: reg}, nil
}
