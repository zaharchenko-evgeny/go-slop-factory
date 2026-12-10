package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// ResetLimitsResult is the JSON payload of `factory task reset-limits`.
type ResetLimitsResult struct {
	Tracker     string    `json:"tracker"`
	ID          string    `json:"id"`
	Environment string    `json:"environment,omitempty"`
	ResetAt     time.Time `json:"reset_at"`
	Reason      string    `json:"reason,omitempty"`
}

func (a *App) cmdTaskResetLimits(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task reset-limits", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	reason := fs.String("reason", "", "why the limit window is reset")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task reset-limits <ref> [--env E] [--tracker TR] [--reason R]")}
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
	at, err := resetTaskLimits(ctx, f, envResolved, ref, *reason)
	if err != nil {
		return err
	}
	res := ResetLimitsResult{
		Tracker:     ref.Tracker,
		ID:          ref.ID,
		Environment: envResolved,
		ResetAt:     at,
		Reason:      *reason,
	}
	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	fmt.Fprintf(a.Stdout, "reset limits for %s:%s env=%s reset_at=%s\n", res.Tracker, res.ID, res.Environment, res.ResetAt.Format(time.RFC3339Nano))
	return nil
}

// resetTaskLimits records a new usage window for one task without deleting run history.
func resetTaskLimits(ctx context.Context, f *openedFactory, env string, ref core.TaskRef, reason string) (time.Time, error) {
	if f.Journal == nil {
		return time.Time{}, fmt.Errorf("factory %q keeps no task usage in a journal to reset", f.Def.Factory.Name)
	}
	resetter, ok := f.Journal.(core.LimitResetter)
	if !ok {
		return time.Time{}, fmt.Errorf("surface %q does not support resetting task limits", f.SurfaceName)
	}
	at := time.Now().UTC()
	if err := resetter.ResetTaskLimits(ctx, env, ref, at, reason); err != nil {
		return time.Time{}, err
	}
	return at, nil
}
