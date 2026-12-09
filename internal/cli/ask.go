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
	channelsArg, question, err := askQuestion(fs.Args())
	if err != nil {
		return err
	}
	var waitDur time.Duration
	if strings.TrimSpace(*waitStr) != "" {
		waitDur, err = time.ParseDuration(strings.TrimSpace(*waitStr))
		if err != nil || waitDur < 0 {
			return &ExitError{Code: 2, Err: fmt.Errorf("invalid --wait duration %q", *waitStr)}
		}
	}

	t, err := a.resolveAskTarget(ctx, dir, surfaceOverride, *envFlag, *taskFlag, *trackerFlag, *nodeFlag)
	if err != nil {
		return err
	}
	defer t.f.Close(ctx)
	pol, err := askPolicyFor(t.def, t.envResolved, t.nodeName)
	if err != nil {
		return err
	}
	channels, err := askChannels(pol, channelsArg, waitDur)
	if err != nil {
		return err
	}
	pollInterval, err := askPollInterval(pol, *intervalStr)
	if err != nil {
		return err
	}
	ev, sent := newAskEvent(t, question, channels, pol, firstNonEmpty(*recipientFlag, pol.Recipient), firstNonEmpty(*titleFlag, pol.Title))
	if err := a.sendAsk(ctx, t, ev); err != nil {
		return err
	}
	if waitDur == 0 {
		return writeJSON(a.Stdout, askBase("sent", sent))
	}
	return a.awaitAsk(ctx, t, pol, sent, waitDur, pollInterval)
}

// askTarget is what `factory ask` resolves before it sends the question: the factory, the task and the node.
type askTarget struct {
	def             core.Definition
	f               *openedFactory
	envResolved     string
	ref             core.TaskRef
	nodeName        string
	surfaceOverride string
	launchStage     string
}

// askSent identifies a question that was sent.
type askSent struct {
	id       string
	askedAt  time.Time
	channels []string
}

// askQuestion reads the optional channel list and the question text from the positional arguments.
func askQuestion(pos []string) (string, string, error) {
	var channelsArg, rawQuestion string
	switch len(pos) {
	case 1:
		rawQuestion = pos[0]
	case 2:
		channelsArg, rawQuestion = pos[0], pos[1]
	default:
		return "", "", &ExitError{Code: 2, Err: errors.New(`usage: factory ask [channels] "<question>" [--wait 30m] [--interval 5m]`)}
	}
	question, err := readMaybeFile(rawQuestion)
	if err != nil {
		return "", "", err
	}
	question = strings.TrimSpace(question)
	if question == "" {
		return "", "", &ExitError{Code: 2, Err: errors.New("question text must not be empty")}
	}
	return channelsArg, question, nil
}

// resolveAskTarget fills the task, environment, node and surface from flags, then the environment and the run context.
func (a *App) resolveAskTarget(ctx context.Context, dir, surfaceOverride, envFlag, taskFlag, trackerFlag, nodeFlag string) (askTarget, error) {
	resolvedDir := resolveAskDir(dir)
	rc, _ := runtimekit.ReadRunContext(resolvedDir)

	envName := firstNonEmpty(envFlag, os.Getenv("FACTORY_ENV"), rc.Env)
	taskArg := firstNonEmpty(taskFlag, os.Getenv("FACTORY_TASK"), rc.Task)
	trackerName := firstNonEmpty(trackerFlag, os.Getenv("FACTORY_TRACKER"), rc.Tracker)
	t := askTarget{
		nodeName:        firstNonEmpty(nodeFlag, os.Getenv("FACTORY_NODE"), rc.Node),
		surfaceOverride: surfaceOverride,
		launchStage:     rc.LaunchStage,
	}
	if t.surfaceOverride == "" && rc.Surface != "" {
		t.surfaceOverride = rc.Surface
	}
	if taskArg == "" {
		return askTarget{}, &ExitError{Code: 2, Err: errors.New("task ID is required (pass --task, set FACTORY_TASK, or run factory begin first)")}
	}

	def, err := plugins.LoadDefinition(resolvedDir)
	if err != nil {
		return askTarget{}, err
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return askTarget{}, err
	}
	f, err := a.openCompiledFactory(ctx, cw, t.surfaceOverride)
	if err != nil {
		return askTarget{}, err
	}
	envResolved, ref, err := bindTask(ctx, f.Engine, envName, parseTaskRef(taskArg, trackerName))
	if err != nil {
		f.Close(ctx)
		return askTarget{}, err
	}
	t.def, t.f, t.envResolved, t.ref = def, f, envResolved, ref
	return t, nil
}

// askPolicyFor returns the ask policy of the node's role, or of the factory when no node is given.
func askPolicyFor(def core.Definition, envResolved, nodeName string) (askkit.AskPolicy, error) {
	if nodeName == "" {
		return askkit.ResolveFactoryAskPolicy(def)
	}
	if _, ok := def.Workflow.Nodes[nodeName]; !ok {
		return askkit.AskPolicy{}, fmt.Errorf("unknown node %q", nodeName)
	}
	pol, err := askkit.ResolveAskPolicy(def, envResolved, nodeName)
	if err != nil {
		return askkit.AskPolicy{}, err
	}
	if !pol.Enabled {
		return askkit.AskPolicy{}, fmt.Errorf("role for node %q is not configured to ask users (set roles.<role>.settings.ask.enabled: true)", nodeName)
	}
	return pol, nil
}

// askChannels picks the channels from the argument or the policy, and requires the tracker channel to wait for a reply.
func askChannels(pol askkit.AskPolicy, channelsArg string, waitDur time.Duration) ([]string, error) {
	channels := pol.Channels
	if channelsArg != "" {
		channels = askkit.ParseChannels(channelsArg)
	}
	if len(channels) == 0 {
		return nil, &ExitError{Code: 2, Err: errors.New("no ask channels specified or configured")}
	}
	if waitDur > 0 && !slices.Contains(channels, askkit.ChannelTracker) {
		return nil, &ExitError{Code: 2, Err: fmt.Errorf("--wait requires %q in channels (got %s)", askkit.ChannelTracker, strings.Join(channels, ","))}
	}
	return channels, nil
}

// askPollInterval returns the tracker poll interval: the --interval flag, else the policy, else the default.
func askPollInterval(pol askkit.AskPolicy, intervalStr string) (time.Duration, error) {
	pollInterval := pol.PollInterval
	if pollInterval <= 0 {
		pollInterval = askkit.DefaultAskPollInterval
	}
	if strings.TrimSpace(intervalStr) == "" {
		return pollInterval, nil
	}
	pollInterval, err := time.ParseDuration(strings.TrimSpace(intervalStr))
	if err != nil || pollInterval <= 0 {
		return 0, &ExitError{Code: 2, Err: fmt.Errorf("invalid --interval duration %q", intervalStr)}
	}
	return pollInterval, nil
}

// newAskEvent builds the ask event for the question and returns it with the identity of the ask.
func newAskEvent(t askTarget, question string, channels []string, pol askkit.AskPolicy, recipient, title string) (core.Event, askSent) {
	questionID := newAskID()
	askedAt := time.Now().UTC()
	ev := core.Event{
		Key:         core.EffectKey(eventAskRequested, t.envResolved, t.ref.Tracker, t.ref.ID, questionID),
		Kind:        eventAskRequested,
		Environment: t.envResolved,
		Task:        t.ref,
		At:          askedAt,
		Data: map[string]any{
			"question_id": questionID,
			"asked_at":    askedAt.Format(time.RFC3339),
			"question":    question,
			"channels":    channels,
			"slot":        pol.Slot,
			"recipient":   recipient,
			"title":       title,
			"node":        t.nodeName,
		},
	}
	return ev, askSent{id: questionID, askedAt: askedAt, channels: channels}
}

// sendAsk hands the ask event to the ask socket, or submits it to the surface.
func (a *App) sendAsk(ctx context.Context, t askTarget, ev core.Event) error {
	if sock := os.Getenv("FACTORY_ASK_SOCKET"); sock != "" {
		if _, err := askkit.SendViaAskSocket(ctx, sock, ev); err != nil {
			return fmt.Errorf("send ask: %w", err)
		}
		return nil
	}
	surf, _, err := a.resolveSurface(t.def, t.surfaceOverride)
	if err != nil {
		return err
	}
	res, err := surf.Submit(ctx, t.def, core.Delivery{Event: ev})
	if err != nil {
		return fmt.Errorf("submit ask: %w", err)
	}
	if res.Queued {
		return errors.New("task is locked by another driver; ask event was queued instead of sent immediately")
	}
	return nil
}

// awaitAsk polls the tracker for a human reply and prints the answer, or the fallback when none comes in time.
func (a *App) awaitAsk(ctx context.Context, t askTarget, pol askkit.AskPolicy, sent askSent, waitDur, pollInterval time.Duration) error {
	tr, ok := t.f.Engine.Tracker(t.ref.Tracker)
	if !ok {
		return fmt.Errorf("tracker %q is not configured", t.ref.Tracker)
	}
	replies, answered, err := waitForHumanReply(ctx, tr, t.ref, sent.id, sent.askedAt, waitDur, pollInterval, a.Stderr)
	if err != nil {
		return err
	}
	if answered {
		out := askBase("answered", sent)
		out["comments"] = replies
		return writeJSON(a.Stdout, out)
	}
	fallback := pol.FallbackOutcome
	if fallback == "" {
		fallback = askkit.DefaultAskFallbackOutcome
	}
	out := askBase("timeout", sent)
	out["fallback_outcome"] = fallback
	out["next_cmd"] = buildFallbackOutcomeCmd(t.surfaceOverride, fallback, t.envResolved, t.ref, t.nodeName, t.launchStage)
	if err := writeJSON(a.Stdout, out); err != nil {
		return err
	}
	return &ExitError{Code: ExitAskTimeout, Err: fmt.Errorf("no answer received within %s", askkit.FormatDuration(waitDur))}
}

// askBase is the JSON answer that every ask status shares.
func askBase(status string, sent askSent) map[string]any {
	return map[string]any{
		"status":      status,
		"question_id": sent.id,
		"asked_at":    sent.askedAt.Format(time.RFC3339),
		"channels":    sent.channels,
	}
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
