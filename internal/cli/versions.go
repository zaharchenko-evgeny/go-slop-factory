package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/orchestratorkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// loadRunning loads the version of the definition that the local daemon runs, so that a command on its
// tasks decides by the same rules. Without a daemon it is the definition in dir.
func (a *App) loadRunning(dir string) (core.Definition, error) {
	if def, running, ok := plugins.LastDefinition(a.Reg, dir); ok && running {
		return def, nil
	}
	return plugins.LoadDefinition(a.Reg, dir)
}

// loadForStart loads the definition in dir. A factory that follows a branch does not run these files,
// so when they are broken the version it ran last says what to follow.
func (a *App) loadForStart(dir, surfaceOverride string) (core.Definition, error) {
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err == nil {
		return def, nil
	}
	if last, _, ok := plugins.LastDefinition(a.Reg, dir); ok && followBranch(last, surfaceOverride) != "" {
		return last, nil
	}
	return def, err
}

// followBranch is the branch that the surface takes its versions from, "" for none.
func followBranch(def core.Definition, surfName string) string {
	_, sc := resolveSurfaceConfig(def, surfName)
	var keys struct {
		Follow string `yaml:"follow"`
	}
	_ = sc.Decode(&keys) // the surface itself reports a bad config
	return keys.Follow
}

// hostsLoop reports whether surf runs its loop on this machine, where the versions are kept. A remote
// one gets its version from `factory deploy`.
func hostsLoop(surf core.Surface) bool {
	_, isExec := surf.(runtimekit.ExecutorSurface)
	return isExec && !isRemote(surf)
}

// startVersion returns what a foreground loop runs: a copy of one version of def, and where the next
// version comes from.
func (a *App) startVersion(ctx context.Context, def core.Definition, surf core.Surface, surfName string) (core.Definition, core.StartOpts, error) {
	opts := core.StartOpts{Foreground: true}
	if !hostsLoop(surf) {
		return def, opts, nil
	}
	sd, err := statekit.NewStateDir(def.Factory.Name)
	if err != nil {
		return def, opts, err
	}
	if err := sd.Init(statekit.OwnerID(def.HomeDir())); err != nil {
		return def, opts, err
	}
	var next core.Definition
	if branch := followBranch(def, surfName); branch != "" {
		next, err = a.startFollowed(ctx, def, sd, branch, surfName)
	} else {
		next, err = plugins.PinDefinition(ctx, a.Reg, def)
	}
	if err != nil {
		return def, opts, err
	}
	if cw, err := core.Compile(next, a.Reg); err == nil {
		if err := a.checkRemovedStages(ctx, cw, surf); err != nil {
			fmt.Fprintf(a.Stderr, "warning: %v\n", err)
		}
	}
	if _, running := sd.ReadLockPID(); !running {
		if err := sd.SetDeployed(next.Dir); err != nil {
			return def, opts, err
		}
	}
	opts.Update = func(ctx context.Context, running core.Definition) (core.Definition, error) {
		return a.wantedVersion(ctx, running, sd, surfName)
	}
	return next, opts, nil
}

// startFollowed returns the version at the tip of branch. When it cannot run, the factory starts on the
// version it ran last and changes over once the branch is fixed.
func (a *App) startFollowed(ctx context.Context, def core.Definition, sd *statekit.StateDir, branch, surfName string) (core.Definition, error) {
	next, err := plugins.FollowDefinition(ctx, a.Reg, def, branch)
	if err == nil {
		if err = a.checkVersion(next, surfName); err == nil {
			return next, nil
		}
	}
	ran, rerr := sd.ReadVersion()
	if rerr != nil || ran.Dir == "" {
		return def, err
	}
	last, lerr := plugins.LoadDefinition(a.Reg, ran.Dir)
	if lerr != nil {
		return def, err
	}
	fmt.Fprintf(a.Stderr, "warning: start on version %s, which ran last: %v\n", last.Version, err)
	return last, nil
}

// wantedVersion is what the running daemon should run now: the tip of the branch it follows, else what
// `factory deploy` or the start named last.
func (a *App) wantedVersion(ctx context.Context, running core.Definition, sd *statekit.StateDir, surfName string) (core.Definition, error) {
	deployed, err := sd.Deployed()
	if err != nil {
		return running, err
	}
	next := running
	if branch := followBranch(running, surfName); branch != "" {
		if next, err = plugins.FollowDefinition(ctx, a.Reg, running, branch); err != nil {
			return next, err
		}
		// A version that no longer follows the branch stays what the daemon runs.
		if next.Dir != deployed {
			if err := sd.SetDeployed(next.Dir); err != nil {
				return next, err
			}
		}
	} else if deployed != "" && deployed != running.Dir {
		if next, err = plugins.LoadDefinition(a.Reg, deployed); err != nil {
			return next, err
		}
	}
	if next.Dir == running.Dir {
		return next, nil
	}
	return next, a.checkVersion(next, surfName)
}

// checkVersion is what `factory deploy` checks before it changes anything.
func (a *App) checkVersion(def core.Definition, surfName string) error {
	spec, err := runtimekit.EngineOf(def.Factory)
	if err != nil {
		return err
	}
	if _, err := versionVerdict(Version, spec, os.Getenv("FACTORY_ALLOW_VERSION_MISMATCH") == "1"); err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	return a.checkSurface(cw, surfName).errorOf()
}

// checkRemovedStages returns a *orchestratorkit.StagesInUseError when the version that runs, or ran
// last, has tasks in a stage that next lacks. Any other error says why it could not look.
func (a *App) checkRemovedStages(ctx context.Context, next *core.CompiledWorkflow, surf core.Surface) error {
	def := next.Definition
	if remote, ok := surf.(runtimekit.RemoteSurface); ok {
		st, tasks, handled, err := remoteSnapshot(ctx, def, surf, remote)
		if err != nil {
			return fmt.Errorf("look for tasks in removed stages: %w", err)
		}
		if !st.Running || !handled {
			return nil
		}
		var held []string
		for _, g := range tasks.Stages {
			if _, ok := next.Stages[g.Stage]; ok || g.Kind == string(core.StageFinal) {
				continue
			}
			for _, t := range g.Tasks {
				held = append(held, g.Stage+": "+t.Tracker+":"+t.ID)
			}
		}
		if len(held) > 0 {
			return &orchestratorkit.StagesInUseError{Tasks: held}
		}
		return nil
	}
	if !hostsLoop(surf) {
		return nil
	}
	sd, err := statekit.NewStateDir(def.Factory.Name)
	if err != nil {
		return err
	}
	ran, err := sd.ReadVersion()
	if err != nil || ran.Dir == "" {
		return err
	}
	last, err := plugins.LoadDefinition(a.Reg, ran.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look for tasks in removed stages: %w", err)
	}
	cw, err := core.Compile(last, a.Reg)
	if err != nil {
		return fmt.Errorf("look for tasks in removed stages: %w", err)
	}
	eng, err := core.NewEngine(cw, a.Reg, core.EngineOptions{})
	if err != nil {
		return fmt.Errorf("look for tasks in removed stages: %w", err)
	}
	defer eng.Close()
	return orchestratorkit.CheckRemovedStages(ctx, eng, next)
}

// refuseRemovedStages is checkRemovedStages for a deploy: a factory that cannot be asked, for example
// because it crashes, can still be deployed.
func (a *App) refuseRemovedStages(ctx context.Context, next *core.CompiledWorkflow, surf core.Surface) error {
	err := a.checkRemovedStages(ctx, next, surf)
	var held *orchestratorkit.StagesInUseError
	if err == nil || errors.As(err, &held) {
		return err
	}
	fmt.Fprintf(a.Stderr, "warning: %v\n", err)
	return nil
}

// handOver gives a deployed definition to the daemon that runs on this machine and says what happens next.
func (a *App) handOver(ctx context.Context, def core.Definition, surf core.Surface, surfName string) (string, error) {
	if !hostsLoop(surf) {
		return "", nil
	}
	if branch := followBranch(def, surfName); branch != "" {
		return fmt.Sprintf("the factory follows branch %s: a change applies once it is merged there", branch), nil
	}
	sd, err := statekit.NewStateDir(def.Factory.Name)
	if err != nil {
		return "", err
	}
	if _, running := sd.ReadLockPID(); !running {
		return "", nil
	}
	next, err := plugins.PinDefinition(ctx, a.Reg, def)
	if err != nil {
		return "", err
	}
	if err := sd.SetDeployed(next.Dir); err != nil {
		return "", err
	}
	return fmt.Sprintf("the running factory changes to version %s at its next poll; running agents finish on the old one", next.Version), nil
}

// unapplied says that the definition in dir differs from the version the daemon runs.
func (a *App) unapplied(ctx context.Context, dir string, running core.Definition, surfName string) string {
	if running.Home == "" {
		return ""
	}
	if branch := followBranch(running, surfName); branch != "" {
		return " follows=" + branch
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return " definition=invalid (" + strings.ReplaceAll(err.Error(), "\n", "; ") + ")"
	}
	want, err := plugins.VersionID(ctx, def)
	have, herr := plugins.VersionID(ctx, running)
	if err != nil || herr != nil || want == have {
		return ""
	}
	return " definition=changed (run `factory deploy` to apply it)"
}
