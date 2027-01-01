package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
)

func (a *App) resolveHaltSurface(def core.Definition, surfaceOverride, cmd string) (core.HaltSurface, string, error) {
	surf, name, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return nil, name, err
	}
	hs, ok := surf.(core.HaltSurface)
	if !ok {
		_, sc := resolveSurfaceConfig(def, surfaceOverride)
		return nil, name, fmt.Errorf("%s only applies to local-halt surfaces (surface %q has type %q); use 'factory stop' to pause remote automations", cmd, name, sc.Type)
	}
	return hs, name, nil
}

func (a *App) cmdHalt(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("halt", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	reason := fs.String("reason", "", "reason for activating kill switch")
	by := fs.String("by", "", "person or automation activating kill switch")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	hs, _, err := a.resolveHaltSurface(def, surfaceOverride, "halt")
	if err != nil {
		return err
	}
	st, err := hs.Halt(ctx, def, core.HaltState{Halted: true, Reason: *reason, By: *by})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, st)
	}
	fmt.Fprintf(a.Stdout, "halted %s (%s)\n", def.Factory.Name, st.Reason)
	return nil
}

func (a *App) cmdResume(ctx context.Context, dir, surfaceOverride string, jsonOut bool) error {
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	hs, _, err := a.resolveHaltSurface(def, surfaceOverride, "resume")
	if err != nil {
		return err
	}
	if err := hs.Resume(ctx, def); err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, core.HaltState{Halted: false})
	}
	fmt.Fprintf(a.Stdout, "resumed %s\n", def.Factory.Name)
	return nil
}
