package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func (a *App) cmdTaskHandback(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task handback", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	outcome := fs.String("outcome", "", "optional workflow outcome to apply on handback")
	note := fs.String("note", "", "optional note for the outcome")
	nodeName := fs.String("node", "", "workflow node name for --outcome (probed if omitted)")
	push := fs.Bool("push", false, "verify git hygiene and push branch before handback")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task handback <ref> [--outcome O] [--note N] [--push] [--node N] [--env E] [--tracker TR]")}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	envResolved, ref, err := bindTask(ctx, f.Engine, *envName, ref)
	if err != nil {
		return err
	}
	facts, err := f.Engine.ReadFacts(ctx, envResolved, ref, nil)
	if err != nil {
		return err
	}

	// Validate outcome upfront before pushing or mutating lease state.
	targetNode := ""
	if *outcome != "" {
		targetNode = *nodeName
		if targetNode == "" {
			targetNode, _ = probeEligibleNode(f.Workflow, envResolved, ref, facts)
		}
		if targetNode == "" {
			return errors.New("--outcome requires an eligible workflow node or explicit --node")
		}
		if err := core.ValidateOutcome(f.Workflow, targetNode, *outcome); err != nil {
			return err
		}
	}

	envSpec := f.Def.Factory.Environments[envResolved]
	res := HandbackResult{}

	// Prefer paths recorded on the active lease so handback works even if --surface changed.
	var lease statekit.Lease
	hasLease := false
	if f.StateDir != nil {
		if l, ok, err := f.StateDir.GetLease(ref.Tracker, ref.ID); err == nil && ok {
			lease = l
			hasLease = true
		}
	}
	writeRepo, hasWrite := envSpec.WriteRepo()
	var ws core.Workspace
	if f.Workspaces != nil {
		localID := f.Workspaces.LocalRunID(ref.ID)
		rootDir := f.Workspaces.RunRoot(f.Def.Factory.Name, localID)
		repoDirs := map[string]string{}
		if hasLease && lease.RootDir != "" {
			rootDir = lease.RootDir
		}
		if hasLease && len(lease.RepoDirs) > 0 {
			for k, v := range lease.RepoDirs {
				repoDirs[k] = v
			}
		} else {
			for _, r := range envSpec.Repos {
				repoDirs[r.Name] = filepath.Join(rootDir, r.Name)
			}
		}
		ws = core.Workspace{
			RunID:     localID,
			RootDir:   rootDir,
			WriteRepo: writeRepo.Name,
			RepoDirs:  repoDirs,
		}
		if hasLease && lease.WorkDir != "" {
			ws.WorkDir = lease.WorkDir
		} else if hasWrite {
			ws.WorkDir = repoDirs[writeRepo.Name]
		}
	}

	if *push {
		if !hasWrite {
			return errors.New("--push requested on read-only environment")
		}
		if f.Workspaces == nil {
			return errors.New("cannot resolve workspace manager for --push")
		}
		branch := lease.Branch
		if branch == "" {
			branch = core.CanonicalBranch(f.Engine.Workflow().Definition, envResolved, facts.Task)
		}
		sha, err := f.Workspaces.PushLocal(ctx, ws, branch)
		if err != nil {
			return err
		}
		res.Pushed = true
		res.HeadSHA = sha
	}

	// Free the branch held by the local checkout so automated daemon runs can use it again.
	if f.Workspaces != nil && ws.RootDir != "" {
		if err := f.Workspaces.ReleaseLocal(ctx, ws); err != nil {
			return fmt.Errorf("release local checkout: %w", err)
		}
	}

	if f.StateDir != nil {
		released, err := f.StateDir.ReleaseLease(ref.Tracker, ref.ID)
		if err != nil {
			return fmt.Errorf("release local lease: %w", err)
		}
		res.Released = released
	}
	if surf, _, err := a.resolveSurface(f.Def, surfaceOverride); err == nil {
		nonce := lease.LeaseID
		if nonce == "" {
			nonce = fmt.Sprint(time.Now().UTC().UnixNano())
		}
		_, _ = surf.Submit(ctx, f.Def, core.Delivery{Event: core.Event{
			Key:         core.EffectKey("local.lease.unset", ref.Tracker, ref.ID, nonce),
			Kind:        trackerkit.EventLabelUnsetRequested,
			Environment: envResolved,
			Task:        ref,
			At:          time.Now().UTC(),
			Data:        map[string]any{"value": localLeaseLabel},
		}})
	}

	if *outcome != "" {
		surf, _, err := a.resolveSurface(f.Def, surfaceOverride)
		if err != nil {
			return err
		}
		rep := core.OutcomeReport{Node: targetNode, Outcome: *outcome, Note: *note}
		sub, err := surf.Submit(ctx, f.Def, core.OutcomeDelivery(envResolved, ref, rep, time.Now().UTC()))
		if err != nil {
			return err
		}
		res.Tick, res.Queued = sub.Tick, sub.Queued
	}

	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	fmt.Fprintf(a.Stdout, "handed back %s:%s (released=%t pushed=%t)\n", ref.Tracker, ref.ID, res.Released, res.Pushed)
	return nil
}
