package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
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
	// Refuse to open while an automated engine run is currently executing on this task.
	if f.Journal != nil {
		if active, err := f.Journal.ListActiveRuns(ctx); err == nil {
			for _, r := range active {
				if r.Tracker == ref.Tracker && r.TaskID == ref.ID {
					return fmt.Errorf("task %s already has an active engine run (%s)", ref, r.RunID)
				}
			}
		}
	}
	facts, err := f.Engine.ReadFacts(ctx, envResolved, ref, nil)
	if err != nil {
		return err
	}
	envSpec := f.Def.Factory.Environments[envResolved]

	// If an active lease already holds an existing checkout on disk, return it untouched so
	// Prepare never wipes uncommitted work when the environment's repo list changed.
	if existing, ok, err := f.StateDir.GetLease(ref.Tracker, ref.ID); err == nil && ok && existing.WorkDir != "" {
		if st, serr := os.Stat(existing.WorkDir); serr == nil && st.IsDir() {
			nodeName, outcomes := probeEligibleNode(f.Workflow, envResolved, ref, facts)
			out := LocalCheckout{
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
			}
			if jsonOut {
				return writeJSON(a.Stdout, out)
			}
			fmt.Fprintf(a.Stdout, "opened %s:%s at %s (branch %s, lease %s)\n", ref.Tracker, ref.ID, existing.WorkDir, existing.Branch, existing.LeaseID)
			return nil
		}
	}

	branch := ""
	if _, hasWrite := envSpec.WriteRepo(); hasWrite {
		branch = core.CanonicalBranch(f.Engine.Workflow().Definition, envResolved, facts.Task)
	}
	ws, err := f.Workspaces.PrepareLocal(ctx, f.Def.Factory.Name, envSpec, ref.ID, branch)
	if err != nil {
		return err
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
		return fmt.Errorf("acquire local lease: %w", err)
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
	out := LocalCheckout{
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
	}
	if jsonOut {
		return writeJSON(a.Stdout, out)
	}
	fmt.Fprintf(a.Stdout, "opened %s:%s at %s (branch %s, lease %s)\n", ref.Tracker, ref.ID, ws.WorkDir, branch, lease.LeaseID)
	return nil
}
