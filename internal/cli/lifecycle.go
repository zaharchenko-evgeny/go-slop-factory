package cli

import (
	"context"
	"flag"
	"fmt"
	"os/signal"
	"strings"
	"syscall"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func (a *App) cmdDeploy(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	planOnly := fs.Bool("plan", false, "print planned diff without writing")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	surf, surfName, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	if err := a.checkSurface(cw, surfName).errorOf(); err != nil {
		return fmt.Errorf("validation failed: %w", err)
	}
	plan, err := surf.Plan(ctx, def)
	if err != nil {
		return err
	}
	if *planOnly {
		if jsonOut {
			return writeJSON(a.Stdout, plan)
		}
		printPlan(a.Stdout, plan)
		return nil
	}
	if err := surf.Apply(ctx, def, plan); err != nil {
		return err
	}
	_ = a.registerDefinition(def)
	if jsonOut {
		return writeJSON(a.Stdout, plan)
	}
	printPlan(a.Stdout, plan)
	fmt.Fprintf(a.Stdout, "deployed %s on surface %s\n", def.Factory.Name, surfName)
	return nil
}

func (a *App) cmdUndeploy(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("undeploy", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	purge := fs.Bool("purge", false, "also delete journal and logs")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	surf, surfName, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	if err := surf.Remove(ctx, def, *purge); err != nil {
		return err
	}
	fmt.Fprintf(a.Stdout, "undeployed %s from surface %s\n", def.Factory.Name, surfName)
	return nil
}

func (a *App) cmdStart(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fg := fs.Bool("foreground", true, "run loop in foreground (default)")
	bg := fs.Bool("background", false, "detach loop into a background daemon")
	plain := fs.Bool("plain", false, "stream plain log lines instead of interactive TUI")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	foreground := *fg && !*bg
	dirs := fs.Args()
	if len(dirs) == 0 {
		dirs = []string{dir}
	}
	sigCtx, cancel := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	if foreground && !*plain && len(dirs) == 1 && isInteractiveTTY(a.Stdin, a.Stdout) {
		def, err := plugins.LoadDefinition(dirs[0])
		if err != nil {
			return err
		}
		surf, surfName, err := a.resolveSurface(def, surfaceOverride)
		if err != nil {
			return err
		}
		return a.runFactoryTUI(sigCtx, def, surf, surfName, true)
	}
	if foreground {
		restore := watchForegroundStop(sigCtx, cancel, a.Stdin)
		defer restore()
	}
	for _, d := range dirs {
		def, err := plugins.LoadDefinition(d)
		if err != nil {
			return err
		}
		surf, surfName, err := a.resolveSurface(def, surfaceOverride)
		if err != nil {
			return err
		}
		if err := surf.Start(sigCtx, def, core.StartOpts{Foreground: foreground}); err != nil {
			return err
		}
		if foreground {
			fmt.Fprintf(a.Stdout, "stopped %s on surface %s\n", def.Factory.Name, surfName)
		} else {
			fmt.Fprintf(a.Stdout, "started %s on surface %s\n", def.Factory.Name, surfName)
		}
	}
	return nil
}

func (a *App) cmdStop(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	now := fs.Bool("now", false, "cancel active runs immediately")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	dirs := fs.Args()
	if len(dirs) == 0 {
		dirs = []string{dir}
	}
	for _, d := range dirs {
		def, err := plugins.LoadDefinition(d)
		if err != nil {
			return err
		}
		surf, surfName, err := a.resolveSurface(def, surfaceOverride)
		if err != nil {
			return err
		}
		if err := surf.Stop(ctx, def, *now); err != nil {
			return err
		}
		fmt.Fprintf(a.Stdout, "stopped %s on surface %s\n", def.Factory.Name, surfName)
	}
	return nil
}

func (a *App) cmdStatus(ctx context.Context, dir, surfaceOverride string, jsonOut bool) error {
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		return err
	}
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	st, err := surf.Status(ctx, def)
	if err != nil {
		return err
	}
	if sd, serr := statekit.NewStateDir(def.Factory.Name); serr == nil {
		if hs, herr := sd.ReadHalt(); herr != nil {
			st.Detail = strings.TrimSpace(st.Detail + " halted=error(" + herr.Error() + ")")
		} else if hs.Halted {
			st.Detail = strings.TrimSpace(st.Detail + " halted=true")
			if hs.Reason != "" {
				st.Detail += " reason=" + hs.Reason
			}
		}
	}
	if jsonOut {
		return writeJSON(a.Stdout, st)
	}
	fmt.Fprintf(a.Stdout, "factory=%s surface=%s deployed=%t running=%t pid=%d active_runs=%d %s\n",
		def.Factory.Name, st.Surface, st.Deployed, st.Running, st.PID, st.ActiveRuns, st.Detail)
	return nil
}
