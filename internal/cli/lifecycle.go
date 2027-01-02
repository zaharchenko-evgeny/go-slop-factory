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
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type lifecycleResult struct {
	Factory string `json:"factory"`
	Surface string `json:"surface"`
	Action  string `json:"action"`
	Now     bool   `json:"now,omitempty"`
	Purge   bool   `json:"purge,omitempty"`
}

func (a *App) cmdDeploy(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	planOnly := fs.Bool("plan", false, "print planned diff without writing")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	if err := a.checkEngineVersion(def); err != nil {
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
	if err := a.refuseRemovedStages(ctx, cw, surf); err != nil {
		return err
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
	next, err := a.handOver(ctx, def, surf, surfName)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, plan)
	}
	printPlan(a.Stdout, plan)
	fmt.Fprintf(a.Stdout, "deployed %s on surface %s\n", def.Factory.Name, surfName)
	if next != "" {
		fmt.Fprintln(a.Stdout, next)
	}
	return nil
}

func (a *App) cmdUndeploy(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("undeploy", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	purge := fs.Bool("purge", false, "also delete journal and logs")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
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
	if jsonOut {
		return writeJSON(a.Stdout, lifecycleResult{
			Factory: def.Factory.Name,
			Surface: surfName,
			Action:  "undeployed",
			Purge:   *purge,
		})
	}
	fmt.Fprintf(a.Stdout, "undeployed %s from surface %s\n", def.Factory.Name, surfName)
	return nil
}

func (a *App) writeLifecycleResults(results []lifecycleResult, jsonOut bool) error {
	if !jsonOut {
		return nil
	}
	if len(results) == 1 {
		return writeJSON(a.Stdout, results[0])
	}
	return writeJSON(a.Stdout, results)
}

func (a *App) cmdStart(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fg := fs.Bool("foreground", true, "run loop in foreground (default)")
	bg := fs.Bool("background", false, "detach loop into a background daemon")
	plain := fs.Bool("plain", false, "stream plain log lines instead of interactive TUI")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	foreground := *fg && !*bg
	explicitFg := false
	fs.Visit(func(f *flag.Flag) { explicitFg = explicitFg || f.Name == "foreground" })
	dirs := fs.Args()
	if len(dirs) == 0 {
		dirs = []string{dir}
	}
	sigCtx, cancel := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	if foreground && !*plain && !jsonOut && len(dirs) == 1 && isInteractiveTTY(a.Stdin, a.Stdout) {
		def, err := a.loadForStart(dirs[0], surfaceOverride)
		if err != nil {
			return err
		}
		surf, surfName, err := a.resolveSurface(def, surfaceOverride)
		if err != nil {
			return err
		}
		if _, isExec := surf.(runtimekit.ExecutorSurface); isExec && (explicitFg || !isRemote(surf)) {
			if err := a.checkEngineVersion(def); err != nil {
				return err
			}
			return a.runFactoryTUI(sigCtx, def, surf, surfName, true)
		}
	}
	results := make([]lifecycleResult, 0, len(dirs))
	for _, d := range dirs {
		res, err := a.startOne(sigCtx, cancel, d, surfaceOverride, foreground, explicitFg, jsonOut)
		if err != nil {
			return err
		}
		results = append(results, res)
	}
	return a.writeLifecycleResults(results, jsonOut)
}

// isRemote reports whether surf hosts its loop elsewhere, in a cluster: a plain `start` then starts it
// there, and only an explicit `start --foreground` runs the loop in this process.
func isRemote(surf core.Surface) bool {
	_, ok := surf.(runtimekit.RemoteSurface)
	return ok
}

func (a *App) startOne(ctx context.Context, cancel context.CancelFunc, dir, surfaceOverride string, foreground, explicitFg, jsonOut bool) (lifecycleResult, error) {
	def, err := a.loadForStart(dir, surfaceOverride)
	if err != nil {
		return lifecycleResult{}, err
	}
	if err := a.checkEngineVersion(def); err != nil {
		return lifecycleResult{}, err
	}
	surf, surfName, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return lifecycleResult{}, err
	}
	_, isExec := surf.(runtimekit.ExecutorSurface)
	blocking := foreground && isExec && (explicitFg || !isRemote(surf))
	if blocking {
		restore := watchForegroundStop(ctx, cancel, a.Stdin)
		defer restore()
	}
	opts := core.StartOpts{}
	if blocking {
		if def, opts, err = a.startVersion(ctx, def, surf, surfName); err != nil {
			return lifecycleResult{}, err
		}
	}
	if err := surf.Start(ctx, def, opts); err != nil {
		return lifecycleResult{}, err
	}
	action := "started"
	if blocking {
		action = "stopped"
	}
	res := lifecycleResult{Factory: def.Factory.Name, Surface: surfName, Action: action}
	if !jsonOut {
		fmt.Fprintf(a.Stdout, "%s %s on surface %s\n", action, def.Factory.Name, surfName)
	}
	return res, nil
}

func (a *App) cmdStop(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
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
	results := make([]lifecycleResult, 0, len(dirs))
	for _, d := range dirs {
		def, err := a.loadRunning(d)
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
		results = append(results, lifecycleResult{Factory: def.Factory.Name, Surface: surfName, Action: "stopped", Now: *now})
		if !jsonOut {
			fmt.Fprintf(a.Stdout, "stopped %s on surface %s\n", def.Factory.Name, surfName)
		}
	}
	return a.writeLifecycleResults(results, jsonOut)
}

func (a *App) cmdStatus(ctx context.Context, dir, surfaceOverride string, jsonOut bool) error {
	def, err := a.loadRunning(dir)
	if err != nil {
		return err
	}
	surf, surfName, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return err
	}
	st, err := surf.Status(ctx, def)
	if err != nil {
		return err
	}
	if hsSurf, ok := surf.(core.HaltSurface); ok {
		if hs, herr := hsSurf.ReadHalt(ctx, def); herr != nil {
			st.Detail = strings.TrimSpace(st.Detail + " halted=error(" + herr.Error() + ")")
		} else if hs.Halted {
			st.Detail = strings.TrimSpace(st.Detail + " halted=true")
			if hs.Reason != "" {
				st.Detail += " reason=" + hs.Reason
			}
		}
	}
	st.Detail += a.unapplied(ctx, dir, def, surfName)
	if jsonOut {
		return writeJSON(a.Stdout, st)
	}
	version := ""
	if st.Version != "" {
		version = " version=" + st.Version
	}
	fmt.Fprintf(a.Stdout, "factory=%s surface=%s deployed=%t running=%t pid=%d active_runs=%d%s %s\n",
		def.Factory.Name, st.Surface, st.Deployed, st.Running, st.PID, st.ActiveRuns, version, st.Detail)
	return nil
}
