package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func (a *App) resolveTaskWorkSurface(def core.Definition, surfaceOverride, cmd string) (runtimekit.TaskWorkSurface, string, error) {
	surf, name, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return nil, name, err
	}
	tws, ok := surf.(runtimekit.TaskWorkSurface)
	if !ok {
		return nil, name, fmt.Errorf("surface %q does not support task %s", name, cmd)
	}
	return tws, name, nil
}

func (a *App) cmdTaskFollowup(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task followup", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	promptRaw := fs.String("prompt", "", "follow-up instructions for the agent (text or @file)")
	nodeName := fs.String("node", "", "workflow node to run as (inferred from latest run or stage if omitted)")
	agentName := fs.String("agent", "", "agent name from factory.yaml to run (overrides node agent)")
	branch := fs.String("branch", "", "branch override")
	noResume := fs.Bool("no-resume", false, "start a fresh agent session instead of resuming the latest one")
	sessionID := fs.String("session", "", "explicit agent session ID to resume")
	push := fs.Bool("push", false, "verify git hygiene and push branch after a successful follow-up")
	outcome := fs.String("outcome", "", "optional workflow outcome to submit after a successful follow-up")
	note := fs.String("note", "", "optional note for --outcome")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task followup <ref> --prompt <text|@file> [--node N] [--agent A] [--branch B] [--no-resume] [--session S] [--push] [--outcome O] [--note N] [--env E] [--tracker TR]")}
	}
	prompt := *promptRaw
	if prompt == "" && fs.NArg() > 1 {
		prompt = strings.Join(fs.Args()[1:], " ")
	}
	var err error
	if prompt, err = readMaybeFile(prompt); err != nil {
		return err
	}
	if strings.TrimSpace(prompt) == "" {
		return &ExitError{Code: 2, Err: errors.New("task followup requires --prompt <text|@file> or prompt text")}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	tws, _, err := a.resolveTaskWorkSurface(def, surfaceOverride, "followup")
	if err != nil {
		return err
	}
	resume := !*noResume
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	res, err := tws.FollowupTask(ctx, def, ref, runtimekit.FollowupOpts{
		Environment: *envName,
		Prompt:      prompt,
		Node:        *nodeName,
		Agent:       *agentName,
		Branch:      *branch,
		Resume:      &resume,
		SessionID:   *sessionID,
		Push:        *push,
		Outcome:     *outcome,
		OutcomeNote: *note,
	})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	fmt.Fprintf(a.Stdout, "followup %s:%s run=%s state=%s resumed=%t pushed=%t\n",
		res.Tracker, res.TaskID, res.RunID, res.State, res.Resumed, res.Pushed)
	if s := strings.TrimSpace(res.Stdout); s != "" {
		fmt.Fprintln(a.Stdout, s)
	}
	return nil
}

func (a *App) cmdTaskExec(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task exec", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	branch := fs.String("branch", "", "branch override")
	push := fs.Bool("push", false, "verify git hygiene and push branch after a successful command")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 2 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task exec <ref> [--branch B] [--push] [--env E] [--tracker TR] -- <cmd> [args...]")}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	tws, _, err := a.resolveTaskWorkSurface(def, surfaceOverride, "exec")
	if err != nil {
		return err
	}
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	res, err := tws.ExecTask(ctx, def, ref, runtimekit.ExecOpts{
		Environment: *envName,
		Branch:      *branch,
		Command:     fs.Args()[1:],
		Push:        *push,
	})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	if s := strings.TrimSpace(res.Stdout); s != "" {
		fmt.Fprintln(a.Stdout, s)
	}
	if s := strings.TrimSpace(res.Stderr); s != "" {
		fmt.Fprintln(a.Stderr, s)
	}
	if res.ExitCode != 0 {
		return &ExitError{Code: res.ExitCode, Err: fmt.Errorf("command exited with status %d", res.ExitCode)}
	}
	return nil
}
