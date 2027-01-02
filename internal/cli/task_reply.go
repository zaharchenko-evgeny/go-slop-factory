package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func (a *App) cmdTaskReply(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task reply", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	author := fs.String("author", "", "comment author (defaults to factory owner, then $USER)")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	decision := fs.String("decision", "", "the answer that the message gives, one of waiting_on.replies; the message itself can then be any text")
	resetLimits := fs.Bool("reset-limits", false, "reset the task's usage limits before waking it")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 2 {
		return &ExitError{Code: 2, Err: errors.New(`usage: factory task reply <ref> "<message>" [--decision D] [--author A] [--env E] [--tracker TR] [--reset-limits]`)}
	}
	body := strings.TrimSpace(strings.Join(fs.Args()[1:], " "))
	if body == "" {
		return &ExitError{Code: 2, Err: errors.New("reply message is empty")}
	}
	if *decision != "" {
		var err error
		if body, err = a.withDecision(dir, body, *decision); err != nil {
			return err
		}
	}
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	if tr, hosted, err := a.hostedTracker(dir, &ref); err != nil {
		return err
	} else if hosted {
		if *author != "" {
			return &ExitError{Code: 2, Err: fmt.Errorf("--author does not work on tracker %q: the comment comes from the account of your token", ref.Tracker)}
		}
		return a.replyAsPerson(ctx, tr, ref, body, dir, surfaceOverride, *envName, *resetLimits, jsonOut)
	}
	inv := invocation{dir: dir, surface: surfaceOverride, args: append([]string{"reply"}, args...), json: jsonOut}
	if forwarded, err := a.forwardCommand(ctx, inv, "task"); forwarded || err != nil {
		return err
	}
	return a.replyOnDisk(ctx, ref, body, replyFlags{dir: dir, surface: surfaceOverride, env: *envName, author: *author, reset: *resetLimits, json: jsonOut})
}

type replyFlags struct {
	dir, surface, env, author string
	reset, json               bool
}

// replyOnDisk writes the answer into a tracker of the factory's own, such as sqlite, and wakes the task.
func (a *App) replyOnDisk(ctx context.Context, ref core.TaskRef, body string, o replyFlags) error {
	f, err := a.openFactory(ctx, o.dir, o.surface)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	envResolved, ref, err := bindTask(ctx, f.Engine, o.env, ref)
	if err != nil {
		return err
	}
	var resetAt time.Time
	if o.reset {
		resetAt, err = resetTaskLimits(ctx, f, envResolved, ref, "task reply --reset-limits")
		if err != nil {
			return err
		}
	}
	tr, ok := f.Engine.Tracker(ref.Tracker)
	if !ok {
		return fmt.Errorf("tracker %q not found", ref.Tracker)
	}
	commenter, ok := tr.(trackerkit.HumanCommenter)
	if !ok {
		if trackerkit.CanReply(tr) {
			return &ExitError{Code: 2, Err: fmt.Errorf("name the tracker of the task: %s:%s", ref.Tracker, ref.ID)}
		}
		return fmt.Errorf("tracker %q does not support CLI replies; reply in the tracker directly", ref.Tracker)
	}
	who := firstNonEmpty(o.author, f.Def.Factory.Owner, os.Getenv("USER"), "human")
	c, err := commenter.AddHumanComment(ctx, ref, who, body)
	if err != nil {
		return fmt.Errorf("reply to %s:%s: %w", ref.Tracker, ref.ID, err)
	}
	surf, _, err := a.resolveSurface(f.Def, o.surface)
	if err != nil {
		return err
	}
	ev := core.Event{
		Key:         core.EffectKey(trackerkit.EventHumanComment, ref.Tracker, ref.ID, c.ID),
		Kind:        trackerkit.EventHumanComment,
		Environment: envResolved,
		Task:        ref,
		At:          c.CreatedAt,
		Data:        map[string]any{"comment_id": c.ID, "author": c.Author},
	}
	subRes, err := surf.Submit(ctx, f.Def, core.Delivery{Event: ev})
	if err != nil {
		return fmt.Errorf("submit comment event for %s:%s: %w", ref.Tracker, ref.ID, err)
	}
	res := replyResult(ref, c, subRes, o.reset, resetAt)
	if o.json {
		return writeJSON(a.Stdout, res)
	}
	status := "applied"
	if res.Queued {
		status = "queued"
	}
	fmt.Fprintf(a.Stdout, "replied %s:%s comment=%s author=%s (%s)\n", res.Tracker, res.ID, c.ID, c.Author, status)
	return nil
}

func (a *App) withDecision(dir, body, decision string) (string, error) {
	def, err := a.loadRunning(dir)
	if err != nil {
		return "", err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return "", err
	}
	if body, err = groupkit.WithChoice(cw, body, decision); err != nil {
		return "", &ExitError{Code: 2, Err: fmt.Errorf("--decision: %w", err)}
	}
	return body, nil
}

// hostedTracker returns the tracker of ref when it is a hosted one. A ref without a tracker belongs to the
// only tracker there is; with several, the engine has to find it, and hosted is false.
func (a *App) hostedTracker(dir string, ref *core.TaskRef) (_ trackerkit.PersonCommenter, hosted bool, err error) {
	def, err := a.loadRunning(dir)
	if err != nil {
		return nil, false, err
	}
	name := ref.Tracker
	if name == "" && len(def.Factory.Trackers) == 1 {
		for name = range def.Factory.Trackers {
		}
	}
	pc, ok := def.Factory.Trackers[name]
	if !ok {
		return nil, false, nil
	}
	tr, err := a.Reg.NewTracker(name, pc)
	if err != nil {
		return nil, false, err
	}
	pt, ok := tr.(trackerkit.PersonCommenter)
	if !ok {
		if c, ok := tr.(io.Closer); ok {
			err = c.Close()
		}
		return nil, false, err
	}
	ref.Tracker = name
	return pt, true, nil
}

// replyAsPerson writes the answer from the account of the person. It runs on their machine on every
// surface, so that their token never goes to where the agents are, and leaves the event to the factory.
func (a *App) replyAsPerson(ctx context.Context, tr trackerkit.PersonCommenter, ref core.TaskRef, body, dir, surface, env string, reset, jsonOut bool) error {
	if os.Getenv(runtimekit.EnvRunID) != "" {
		return &ExitError{Code: 2, Err: errors.New("an agent in a run cannot answer for a person: use `factory ask` or an outcome")}
	}
	var limits ResetLimitsResult
	if reset {
		args := []string{"-C", dir, "--json"}
		if surface != "" {
			args = append(args, "--surface", surface)
		}
		args = append(args, "task", "reset-limits", ref.ID, "--tracker", ref.Tracker, "--reason", "task reply --reset-limits")
		if env != "" {
			args = append(args, "--env", env)
		}
		var out bytes.Buffer
		sub := *a
		sub.Stdout = &out
		if err := sub.Run(ctx, args); err != nil {
			return fmt.Errorf("reset the limits of %s:%s: %w", ref.Tracker, ref.ID, err)
		}
		if err := json.Unmarshal(out.Bytes(), &limits); err != nil {
			return fmt.Errorf("parse task reset-limits: %w", err)
		}
	}
	c, err := tr.CommentAsPerson(ctx, ref, body)
	if err != nil {
		return fmt.Errorf("reply to %s:%s: %w", ref.Tracker, ref.ID, err)
	}
	if jsonOut {
		return writeJSON(a.Stdout, replyResult(ref, c, core.SubmitResult{Queued: true}, reset, limits.ResetAt))
	}
	fmt.Fprintf(a.Stdout, "replied %s:%s comment=%s author=%s (the factory sees it at its next look at the tracker)\n", ref.Tracker, ref.ID, c.ID, c.Author)
	return nil
}

func replyResult(ref core.TaskRef, comment any, sub core.SubmitResult, reset bool, at time.Time) ReplyResult {
	res := ReplyResult{Tracker: ref.Tracker, ID: ref.ID, Comment: comment, Tick: sub.Tick, Queued: sub.Queued}
	if reset {
		res.LimitsReset = true
		res.ResetAt = &at
	}
	return res
}
