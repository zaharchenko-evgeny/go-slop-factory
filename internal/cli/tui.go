package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/tui"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
)

func isInteractiveTTY(stdin io.Reader, stdout io.Writer) bool {
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	return isCharDevice(stdin) && isCharDevice(stdout)
}

func isCharDevice(stream any) bool {
	f, ok := stream.(*os.File)
	if !ok || f == nil {
		return false
	}
	info, err := f.Stat()
	return err == nil && (info.Mode()&os.ModeCharDevice) != 0
}

func (a *App) cmdTUI(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	def, err := a.loadRunning(dir)
	if err != nil {
		return err
	}
	surf, surfName, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	return a.runFactoryTUI(ctx, def, surf, surfName, false)
}

func (a *App) runFactoryTUI(ctx context.Context, def core.Definition, surf core.Surface, surfName string, withDaemon bool) error {
	var start core.StartOpts
	if withDaemon {
		var err error
		if def, start, err = a.startVersion(ctx, def, surf, surfName); err != nil {
			return err
		}
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	f, err := a.openCompiledFactory(ctx, cw, surfName)
	if err != nil {
		return err
	}
	defer f.Close(ctx)

	var keys surfaceKeys
	_ = f.SurfaceCfg.Decode(&keys)
	openJournal := func() (ui.RunJournal, error) {
		if f.StateDir == nil {
			return nil, os.ErrNotExist
		}
		return a.openExistingJournal(surf, f.SurfaceCfg, keys.Extra, f.StateDir)
	}
	backend := tui.NewLiveBackend(tui.LiveBackendConfig{
		Def:         def,
		Workflow:    cw,
		Engine:      f.Engine,
		Surface:     surf,
		StateDir:    f.StateDir,
		Journal:     f.Journal,
		OpenJournal: openJournal,
	})
	defer backend.Close()

	opts := tui.Options{Backend: backend}
	var daemonCancel context.CancelFunc
	var daemonDone chan error
	if withDaemon {
		logs := tui.NewLogBuffer(500)
		restoreLogs := tui.InstallSlogCapture(logs)
		defer restoreLogs()

		var daemonCtx context.Context
		daemonCtx, daemonCancel = context.WithCancel(context.WithoutCancel(ctx))
		defer daemonCancel()
		daemonDone = make(chan error, 1)
		go func() {
			daemonDone <- surf.Start(daemonCtx, def, start)
		}()

		opts.Logs = logs
		opts.DaemonDone = daemonDone
		opts.StopDaemon = daemonCancel
		opts.ForceStop = daemonCancel
	}

	finalModel, runErr := tui.Run(ctx, a.Stdin, a.Stdout, opts)
	if withDaemon {
		daemonCancel()
		if runErr != nil {
			return runErr
		}
		if derr := finalModel.DaemonErr(); derr != nil && !errors.Is(derr, context.Canceled) {
			return derr
		}
		fmt.Fprintf(a.Stdout, "stopped %s on surface %s\n", def.Factory.Name, surfName)
		return nil
	}
	return runErr
}
