package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// ExitAskTimeout is returned by `factory ask --wait <dur>` when no human reply arrives in time.
const ExitAskTimeout = 124

const eventAskRequested = askkit.EventAskRequested

func newAskID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "ask-" + hex.EncodeToString(b[:])
}

func resolveAskDir(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, "factory.yaml")); err == nil {
		return dir
	}
	if envDir := os.Getenv("FACTORY_DIR"); envDir != "" {
		return envDir
	}
	if rc, err := runtimekit.ReadRunContext(dir); err == nil && rc.Dir != "" {
		return rc.Dir
	}
	return dir
}

// cmdAsk sends a question through the `ask` effect and optionally polls the tracker for a human reply.
//
// Usage:
//
//	factory ask [channels] "<question>" [--wait 30m] [--interval 5m]
func (a *App) cmdAsk(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	waitStr := fs.String("wait", "", "wait duration for a human reply in the tracker (e.g. 30m); omit to send only")
	intervalStr := fs.String("interval", "", "tracker poll interval while waiting (default from role/factory, 5m)")
	envFlag := fs.String("env", "", "environment name (defaults to FACTORY_ENV or run context)")
	taskFlag := fs.String("task", "", "task ID or tracker:id (defaults to FACTORY_TASK or run context)")
	trackerFlag := fs.String("tracker", "", "tracker name (defaults to FACTORY_TRACKER or run context)")
	nodeFlag := fs.String("node", "", "workflow node name (defaults to FACTORY_NODE or run context)")
	recipientFlag := fs.String("recipient", "", "override notification recipient")
	titleFlag := fs.String("title", "", "override notification title")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}

	pos := fs.Args()
	var channelsArg, rawQuestion string
	switch len(pos) {
	case 1:
		rawQuestion = pos[0]
	case 2:
		channelsArg, rawQuestion = pos[0], pos[1]
	default:
		return &ExitError{Code: 2, Err: errors.New(`usage: factory ask [channels] "<question>" [--wait 30m] [--interval 5m]`)}
	}
	question, err := readMaybeFile(rawQuestion)
	if err != nil {
		return err
	}
	question = strings.TrimSpace(question)
	if question == "" {
		return &ExitError{Code: 2, Err: errors.New("question text must not be empty")}
	}

	var waitDur time.Duration
	if strings.TrimSpace(*waitStr) != "" {
		waitDur, err = time.ParseDuration(strings.TrimSpace(*waitStr))
		if err != nil || waitDur < 0 {
			return &ExitError{Code: 2, Err: fmt.Errorf("invalid --wait duration %q", *waitStr)}
		}
	}

	resolvedDir := resolveAskDir(dir)
	rc, _ := runtimekit.ReadRunContext(resolvedDir)

	envName := firstNonEmpty(*envFlag, os.Getenv("FACTORY_ENV"), rc.Env)
	taskArg := firstNonEmpty(*taskFlag, os.Getenv("FACTORY_TASK"), rc.Task)
	trackerName := firstNonEmpty(*trackerFlag, os.Getenv("FACTORY_TRACKER"), rc.Tracker)
	nodeName := firstNonEmpty(*nodeFlag, os.Getenv("FACTORY_NODE"), rc.Node)
	if surfaceOverride == "" && rc.Surface != "" {
		surfaceOverride = rc.Surface
	}
	if taskArg == "" {
		return &ExitError{Code: 2, Err: errors.New("task ID is required (pass --task, set FACTORY_TASK, or run factory begin first)")}
	}

	def, err := plugins.LoadDefinition(resolvedDir)
	if err != nil {
		return err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}

	f, err := a.openCompiledFactory(ctx, cw, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)

	envResolved, ref, err := bindTask(ctx, f.Engine, envName, parseTaskRef(taskArg, trackerName))
	if err != nil {
		return err
	}

	var pol askkit.AskPolicy
	if nodeName != "" {
		if _, ok := def.Workflow.Nodes[nodeName]; !ok {
			return fmt.Errorf("unknown node %q", nodeName)
		}
		pol, err = askkit.ResolveAskPolicy(def, envResolved, nodeName)
		if err != nil {
			return err
		}
		if !pol.Enabled {
			return fmt.Errorf("role for node %q is not configured to ask users (set roles.<role>.settings.ask.enabled: true)", nodeName)
		}
	} else {
		pol, err = askkit.ResolveFactoryAskPolicy(def)
		if err != nil {
			return err
		}
	}

	channels := pol.Channels
	if channelsArg != "" {
		channels = askkit.ParseChannels(channelsArg)
	}
	if len(channels) == 0 {
		return &ExitError{Code: 2, Err: errors.New("no ask channels specified or configured")}
	}
	if waitDur > 0 && !slices.Contains(channels, askkit.ChannelTracker) {
		return &ExitError{Code: 2, Err: fmt.Errorf("--wait requires %q in channels (got %s)", askkit.ChannelTracker, strings.Join(channels, ","))}
	}

	pollInterval := pol.PollInterval
	if pollInterval <= 0 {
		pollInterval = askkit.DefaultAskPollInterval
	}
	if strings.TrimSpace(*intervalStr) != "" {
		pollInterval, err = time.ParseDuration(strings.TrimSpace(*intervalStr))
		if err != nil || pollInterval <= 0 {
			return &ExitError{Code: 2, Err: fmt.Errorf("invalid --interval duration %q", *intervalStr)}
		}
	}

	questionID := newAskID()
	askedAt := time.Now().UTC()
	ev := core.Event{
		Key:         core.EffectKey(eventAskRequested, envResolved, ref.Tracker, ref.ID, questionID),
		Kind:        eventAskRequested,
		Environment: envResolved,
		Task:        ref,
		At:          askedAt,
		Data: map[string]any{
			"question_id": questionID,
			"asked_at":    askedAt.Format(time.RFC3339),
			"question":    question,
			"channels":    channels,
			"slot":        pol.Slot,
			"recipient":   firstNonEmpty(*recipientFlag, pol.Recipient),
			"title":       firstNonEmpty(*titleFlag, pol.Title),
			"node":        nodeName,
		},
	}

	if sock := os.Getenv("FACTORY_ASK_SOCKET"); sock != "" {
		if _, err := askkit.SendViaAskSocket(ctx, sock, ev); err != nil {
			return fmt.Errorf("send ask: %w", err)
		}
	} else {
		surf, _, err := a.resolveSurface(def, surfaceOverride)
		if err != nil {
			return err
		}
		res, err := surf.Submit(ctx, def, core.Delivery{Event: ev})
		if err != nil {
			return fmt.Errorf("submit ask: %w", err)
		}
		if res.Queued {
			return errors.New("task is locked by another driver; ask event was queued instead of sent immediately")
		}
	}

	if waitDur == 0 {
		return writeJSON(a.Stdout, map[string]any{
			"status":      "sent",
			"question_id": questionID,
			"asked_at":    askedAt.Format(time.RFC3339),
			"channels":    channels,
		})
	}

	tr, ok := f.Engine.Tracker(ref.Tracker)
	if !ok {
		return fmt.Errorf("tracker %q is not configured", ref.Tracker)
	}
	replies, answered, err := waitForHumanReply(ctx, tr, ref, questionID, askedAt, waitDur, pollInterval, a.Stderr)
	if err != nil {
		return err
	}
	if answered {
		return writeJSON(a.Stdout, map[string]any{
			"status":      "answered",
			"question_id": questionID,
			"asked_at":    askedAt.Format(time.RFC3339),
			"channels":    channels,
			"comments":    replies,
		})
	}

	fallback := pol.FallbackOutcome
	if fallback == "" {
		fallback = askkit.DefaultAskFallbackOutcome
	}
	nextCmd := buildFallbackOutcomeCmd(surfaceOverride, fallback, envResolved, ref, nodeName, rc.LaunchStage)
	if err := writeJSON(a.Stdout, map[string]any{
		"status":           "timeout",
		"question_id":      questionID,
		"asked_at":         askedAt.Format(time.RFC3339),
		"channels":         channels,
		"fallback_outcome": fallback,
		"next_cmd":         nextCmd,
	}); err != nil {
		return err
	}
	return &ExitError{Code: ExitAskTimeout, Err: fmt.Errorf("no answer received within %s", askkit.FormatDuration(waitDur))}
}

func waitForHumanReply(
	ctx context.Context,
	tr core.Tracker,
	ref core.TaskRef,
	questionID string,
	askedAt time.Time,
	waitDur, pollInterval time.Duration,
	stderr interface{ Write([]byte) (int, error) },
) ([]trackerkit.Comment, bool, error) {
	deadline := time.Now().Add(waitDur)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			// Do one final check right at the deadline so an answer just before timeout is not missed.
			if replies, ok, err := checkHumanReplies(ctx, tr, ref, questionID, askedAt); err == nil && ok {
				return replies, true, nil
			}
			return nil, false, nil
		}
		sleep := pollInterval
		if remaining < sleep {
			sleep = remaining
		}
		timer := time.NewTimer(sleep)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, false, ctx.Err()
		case <-timer.C:
		}
		replies, ok, err := checkHumanReplies(ctx, tr, ref, questionID, askedAt)
		if err != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			if stderr != nil {
				fmt.Fprintf(stderr, "ask wait poll %s: %v\n", ref, err)
			}
			continue
		}
		if ok {
			return replies, true, nil
		}
	}
}

func checkHumanReplies(ctx context.Context, tr core.Tracker, ref core.TaskRef, questionID string, askedAt time.Time) ([]trackerkit.Comment, bool, error) {
	tf, err := tr.ReadTask(ctx, ref)
	if err != nil {
		return nil, false, err
	}
	replies := askkit.HumanRepliesAfter(trackerkit.Comments(tf), questionID, askedAt)
	return replies, len(replies) > 0, nil
}

func buildFallbackOutcomeCmd(surface, outcome, envName string, ref core.TaskRef, nodeName, launchStage string) string {
	if os.Getenv("FACTORY_OUT") != "" {
		return fmt.Sprintf(`factory outcome %s --questions "<question>"`, outcome)
	}
	var b strings.Builder
	b.WriteString("factory")
	if surface != "" {
		b.WriteString(" --surface ")
		b.WriteString(surface)
	}
	fmt.Fprintf(&b, " outcome %s --apply --env %s --task %s", outcome, envName, ref.ID)
	if nodeName != "" {
		b.WriteString(" --node ")
		b.WriteString(nodeName)
	}
	if launchStage != "" {
		b.WriteString(" --launch-stage ")
		b.WriteString(launchStage)
	}
	b.WriteString(` --questions "<question>"`)
	return b.String()
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
