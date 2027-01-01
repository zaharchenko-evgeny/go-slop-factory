package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func probeEligibleNode(cw *core.CompiledWorkflow, envName string, ref core.TaskRef, facts core.Facts) (string, []string) {
	for _, ev := range core.ProbeEvents(cw, envName, ref, facts.Task.Stage, "local-open") {
		effs, _ := core.Decide(cw, facts, ev)
		for _, ef := range effs {
			if ef.Kind == core.EffectRunStart {
				nodeName := fmt.Sprint(ef.Args["node"])
				if desc, err := core.DescribeNode(cw, nodeName); err == nil {
					names := make([]string, 0, len(desc.Outcomes))
					for _, o := range desc.Outcomes {
						names = append(names, o.Name)
					}
					return nodeName, names
				}
				return nodeName, nil
			}
		}
	}
	return "", nil
}

func (a *App) cmdTaskOpen(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task open", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task open <ref> [--env E] [--tracker TR]")}
	}
	if err := a.refuseRemoteCheckout(dir, surfaceOverride, "open"); err != nil {
		return err
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	if f.StateDir == nil || f.Workspaces == nil {
		return errors.New("cannot resolve local state directory for checkout")
	}
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	envResolved, ref, err := bindTask(ctx, f.Engine, *envName, ref)
	if err != nil {
		return err
	}
	if err := refuseActiveRun(ctx, f, ref); err != nil {
		return err
	}
	facts, err := f.Engine.ReadFacts(ctx, envResolved, ref, nil)
	if err != nil {
		return err
	}
	out, reused := reuseCheckout(f, envResolved, ref, facts)
	if !reused {
		if out, err = a.prepareCheckout(ctx, f, surfaceOverride, envResolved, ref, facts); err != nil {
			return err
		}
	}
	return a.printCheckout(ref, out, jsonOut)
}

// refuseRemoteCheckout fails task open and handback on a surface whose state lives elsewhere: the
// lease, the checkout and the push would land in this machine's state dir, which that surface never reads.
func (a *App) refuseRemoteCheckout(dir, surfaceOverride, verb string) error {
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return nil // the command reports the bad definition itself
	}
	surf, name, err := a.resolveSurface(def, surfaceOverride)
	if err != nil || !isRemote(surf) {
		return nil
	}
	return fmt.Errorf("task %s: surface %q keeps its state in a cluster, so a checkout cannot be leased on this machine; work on the task there with `factory --surface %s task followup` or `task exec`", verb, name, name)
}

// refuseActiveRun fails when an automated engine run is currently executing on the task.
func refuseActiveRun(ctx context.Context, f *openedFactory, ref core.TaskRef) error {
	if f.Journal == nil {
		return nil
	}
	active, err := f.Journal.ListActiveRuns(ctx)
	if err != nil {
		return nil
	}
	for _, r := range active {
		if r.Tracker == ref.Tracker && r.TaskID == ref.ID {
			return fmt.Errorf("task %s already has an active engine run (%s)", ref, r.RunID)
		}
	}
	return nil
}

// reuseCheckout returns the checkout that an active lease already holds on disk, untouched, so Prepare
// never wipes uncommitted work when the environment's repo list changed.
func reuseCheckout(f *openedFactory, envResolved string, ref core.TaskRef, facts core.Facts) (LocalCheckout, bool) {
	existing, ok, err := f.StateDir.GetLease(ref.Tracker, ref.ID)
	if err != nil || !ok || existing.WorkDir == "" {
		return LocalCheckout{}, false
	}
	if st, serr := os.Stat(existing.WorkDir); serr != nil || !st.IsDir() {
		return LocalCheckout{}, false
	}
	nodeName, outcomes := probeEligibleNode(f.Workflow, envResolved, ref, facts)
	return LocalCheckout{
		Factory:      f.Def.Factory.Name,
		Environment:  existing.Environment,
		Task:         facts.Task,
		PR:           vcs.PRFromFacts(facts),
		RootDir:      existing.RootDir,
		WorkDir:      existing.WorkDir,
		RepoDirs:     existing.RepoDirs,
		Branch:       existing.Branch,
		EligibleNode: nodeName,
		Outcomes:     outcomes,
		LeaseID:      existing.LeaseID,
	}, true
}

// prepareCheckout prepares a local workspace for the task, acquires its lease and marks the tracker task as checked out.
func (a *App) prepareCheckout(ctx context.Context, f *openedFactory, surfaceOverride, envResolved string, ref core.TaskRef, facts core.Facts) (LocalCheckout, error) {
	envSpec := f.Def.Factory.Environments[envResolved]
	branch := ""
	if _, hasWrite := envSpec.WriteRepo(); hasWrite {
		branch = vcs.CanonicalBranch(f.Engine.Workflow().Definition, envResolved, facts.Task)
	}
	ws, err := f.Workspaces.PrepareLocal(ctx, f.Def.Factory.Name, envSpec, ref.ID, branch)
	if err != nil {
		return LocalCheckout{}, err
	}
	lease, err := f.StateDir.AcquireLease(statekit.Lease{
		Factory:     f.Def.Factory.Name,
		Environment: envResolved,
		Tracker:     ref.Tracker,
		TaskID:      ref.ID,
		RootDir:     ws.RootDir,
		WorkDir:     ws.WorkDir,
		RepoDirs:    ws.RepoDirs,
		Branch:      branch,
	})
	if err != nil {
		return LocalCheckout{}, fmt.Errorf("acquire local lease: %w", err)
	}
	if surf, _, err := a.resolveSurface(f.Def, surfaceOverride); err == nil {
		_, _ = surf.Submit(ctx, f.Def, core.Delivery{Event: core.Event{
			Key:         core.EffectKey("local.lease.set", ref.Tracker, ref.ID, lease.LeaseID),
			Kind:        trackerkit.EventLabelSetRequested,
			Environment: envResolved,
			Task:        ref,
			At:          time.Now().UTC(),
			Data:        map[string]any{"value": localLeaseLabel},
		}})
	}
	nodeName, outcomes := probeEligibleNode(f.Workflow, envResolved, ref, facts)
	return LocalCheckout{
		Factory:      f.Def.Factory.Name,
		Environment:  envResolved,
		Task:         facts.Task,
		PR:           vcs.PRFromFacts(facts),
		RootDir:      ws.RootDir,
		WorkDir:      ws.WorkDir,
		RepoDirs:     ws.RepoDirs,
		Branch:       branch,
		EligibleNode: nodeName,
		Outcomes:     outcomes,
		LeaseID:      lease.LeaseID,
	}, nil
}

// printCheckout writes the opened checkout as JSON, or as one line of text.
func (a *App) printCheckout(ref core.TaskRef, out LocalCheckout, jsonOut bool) error {
	if jsonOut {
		return writeJSON(a.Stdout, out)
	}
	fmt.Fprintf(a.Stdout, "opened %s:%s at %s (branch %s, lease %s)\n", ref.Tracker, ref.ID, out.WorkDir, out.Branch, out.LeaseID)
	return nil
}
