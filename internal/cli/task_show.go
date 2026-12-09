package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func (a *App) cmdTaskShow(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task show", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task show <ref> [--env E] [--tracker TR]")}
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
	detail, err := f.Reader().TaskDetail(ctx, ref.Tracker, ref.ID)
	if err != nil {
		return err
	}
	view := TaskShowView{TaskDetail: detail}
	envSpec := f.Def.Factory.Environments[envResolved]
	if writeRepo, ok := envSpec.WriteRepo(); ok {
		view.Branch = vcs.CanonicalBranch(f.Engine.Workflow().Definition, envResolved, detail.Task)
		if f.StateDir != nil {
			if lease, ok, err := f.StateDir.GetLease(ref.Tracker, ref.ID); err == nil && ok && lease.WorkDir != "" {
				view.WorkDir = lease.WorkDir
			} else if f.Workspaces != nil {
				candidate := filepath.Join(f.Workspaces.RunRoot(f.Def.Factory.Name, f.Workspaces.LocalRunID(ref.ID)), writeRepo.Name)
				if st, err := os.Stat(candidate); err == nil && st.IsDir() {
					view.WorkDir = candidate
				}
			}
		}
	}
	if jsonOut {
		return writeJSON(a.Stdout, view)
	}
	fmt.Fprintf(a.Stdout, "%s:%s stage=%s branch=%s %s\n", view.Task.Tracker, view.Task.ID, view.Task.Stage, view.Branch, view.Task.Title)
	return nil
}
