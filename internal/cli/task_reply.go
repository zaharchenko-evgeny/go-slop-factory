package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func (a *App) cmdTaskReply(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task reply", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	author := fs.String("author", "", "comment author (defaults to factory owner, then $USER)")
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 2 {
		return &ExitError{Code: 2, Err: errors.New(`usage: factory task reply <ref> "<message>" [--author A] [--env E] [--tracker TR]`)}
	}
	body := strings.TrimSpace(strings.Join(fs.Args()[1:], " "))
	if body == "" {
		return &ExitError{Code: 2, Err: errors.New("reply message is empty")}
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
	tr, ok := f.Engine.Tracker(ref.Tracker)
	if !ok {
		return fmt.Errorf("tracker %q not found", ref.Tracker)
	}
	commenter, ok := tr.(trackerkit.HumanCommenter)
	if !ok {
		return fmt.Errorf("tracker %q does not support CLI replies; reply in the tracker directly", ref.Tracker)
	}
	who := firstNonEmpty(*author, f.Def.Factory.Owner, os.Getenv("USER"), "human")
	c, err := commenter.AddHumanComment(ctx, ref, who, body)
	if err != nil {
		return fmt.Errorf("reply to %s:%s: %w", ref.Tracker, ref.ID, err)
	}
	surf, _, err := a.resolveSurface(f.Def, surfaceOverride)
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
	res := ReplyResult{
		Tracker: ref.Tracker,
		ID:      ref.ID,
		Comment: c,
		Tick:    subRes.Tick,
		Queued:  subRes.Queued,
	}
	if jsonOut {
		return writeJSON(a.Stdout, res)
	}
	status := "applied"
	if res.Queued {
		status = "queued"
	}
	fmt.Fprintf(a.Stdout, "replied %s:%s comment=%s author=%s (%s)\n", ref.Tracker, ref.ID, c.ID, c.Author, status)
	return nil
}
