package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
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
	if err := a.refuseRemoteCheckout(dir, surfaceOverride, "handback"); err != nil {
		return err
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
	targetNode, err := handbackOutcomeNode(f, envResolved, ref, facts, *outcome, *nodeName)
	if err != nil {
		return err
	}

	envSpec := f.Def.Factory.Environments[envResolved]
	_, hasWrite := envSpec.WriteRepo()
	res := HandbackResult{}
	lease, hasLease := activeLease(f, ref)
	ws := handbackWorkspace(f, envSpec, ref, lease, hasLease)
	if *push {
		sha, err := pushHandback(ctx, f, ws, lease, envResolved, facts, hasWrite)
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
	a.unsetLeaseLabel(ctx, f, surfaceOverride, envResolved, ref, lease)
	if *outcome != "" {
		sub, err := a.submitHandbackOutcome(ctx, f, surfaceOverride, envResolved, ref, targetNode, *outcome, *note)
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

// handbackOutcomeNode validates the outcome before any push or lease change and returns the node it applies to.
func handbackOutcomeNode(f *openedFactory, envResolved string, ref core.TaskRef, facts core.Facts, outcome, nodeName string) (string, error) {
	if outcome == "" {
		return "", nil
	}
	targetNode := nodeName
	if targetNode == "" {
		targetNode, _ = probeEligibleNode(f.Workflow, envResolved, ref, facts)
	}
	if targetNode == "" {
		return "", errors.New("--outcome requires an eligible workflow node or explicit --node")
	}
	if err := core.ValidateOutcome(f.Workflow, targetNode, outcome); err != nil {
		return "", err
	}
	return targetNode, nil
}

// activeLease returns the lease that the local checkout holds for the task, if any.
func activeLease(f *openedFactory, ref core.TaskRef) (statekit.Lease, bool) {
	if f.StateDir == nil {
		return statekit.Lease{}, false
	}
	lease, ok, err := f.StateDir.GetLease(ref.Tracker, ref.ID)
	if err != nil || !ok {
		return statekit.Lease{}, false
	}
	return lease, true
}

// handbackWorkspace locates the local checkout. It prefers the paths recorded on the active lease, so handback works even if --surface changed.
func handbackWorkspace(f *openedFactory, envSpec core.EnvironmentSpec, ref core.TaskRef, lease statekit.Lease, hasLease bool) runtimekit.Workspace {
	if f.Workspaces == nil {
		return runtimekit.Workspace{}
	}
	writeRepos := envSpec.WriteRepos()
	writeNames := make([]string, len(writeRepos))
	for i, r := range writeRepos {
		writeNames[i] = r.Name
	}
	primaryWrite := ""
	if len(writeNames) > 0 {
		primaryWrite = writeNames[0]
	}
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
	ws := runtimekit.Workspace{
		RunID:      localID,
		RootDir:    rootDir,
		WriteRepo:  primaryWrite,
		WriteRepos: writeNames,
		RepoDirs:   repoDirs,
	}
	if hasLease && lease.WorkDir != "" {
		ws.WorkDir = lease.WorkDir
	} else if len(writeNames) == 1 {
		ws.WorkDir = repoDirs[writeNames[0]]
	} else if len(writeNames) > 1 {
		ws.WorkDir = rootDir
	}
	return ws
}

// pushHandback pushes the checkout's branch and returns the head it pushed.
func pushHandback(ctx context.Context, f *openedFactory, ws runtimekit.Workspace, lease statekit.Lease, envResolved string, facts core.Facts, hasWrite bool) (string, error) {
	if !hasWrite {
		return "", errors.New("--push requested on read-only environment")
	}
	if f.Workspaces == nil {
		return "", errors.New("cannot resolve workspace manager for --push")
	}
	branch := lease.Branch
	if branch == "" {
		branch = vcs.CanonicalBranch(f.Engine.Workflow().Definition, envResolved, facts.Task)
	}
	return f.Workspaces.PushLocal(ctx, ws, branch)
}

// unsetLeaseLabel clears the local-lease label on the tracker task, when the surface is reachable.
func (a *App) unsetLeaseLabel(ctx context.Context, f *openedFactory, surfaceOverride, envResolved string, ref core.TaskRef, lease statekit.Lease) {
	surf, _, err := a.resolveSurface(f.Def, surfaceOverride)
	if err != nil {
		return
	}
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

// submitHandbackOutcome applies the handback outcome to the task through the surface.
func (a *App) submitHandbackOutcome(ctx context.Context, f *openedFactory, surfaceOverride, envResolved string, ref core.TaskRef, targetNode, outcome, note string) (core.SubmitResult, error) {
	surf, _, err := a.resolveSurface(f.Def, surfaceOverride)
	if err != nil {
		return core.SubmitResult{}, err
	}
	rep := core.OutcomeReport{Node: targetNode, Outcome: outcome, Note: note}
	return surf.Submit(ctx, f.Def, core.OutcomeDelivery(envResolved, ref, rep, time.Now().UTC()))
}
