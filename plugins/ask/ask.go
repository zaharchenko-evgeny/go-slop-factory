// Package ask implements the role-driven "ask" effect plugin: it dispatches agent questions
// to the task's tracker and any configured notification channels, embeds a machine-readable
// question marker for reply detection, and exposes `ask.*` facts to CEL rules.
package ask

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

//go:embed doc.md
var docMD string

// EffectAsk is the separate effect kind handled by this plugin.
const EffectAsk = "ask"

// EventAskRequested is the wake event submitted by `factory ask` to trigger EffectAsk.
const EventAskRequested = askkit.EventAskRequested

// ChannelTracker routes the question to the task's configured core.Tracker as a comment.
const ChannelTracker = askkit.ChannelTracker

// Plugin registers the "ask" effect handler, domain rule, facts provider, and config validator.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "ask" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterEffectHandler(EffectAsk, func(name string, cfg map[string]any) (core.EffectHandler, error) {
		return New(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindEffectHandler,
		Name:       EffectAsk,
		ConfigPath: "factory.yaml: effects.ask / roles.<name>.settings.ask",
		Summary:    "Dispatches agent questions to tracker and notification channels and exposes ask.* facts.",
		Doc:        docMD,
	})
	r.RegisterDomain(core.Domain{
		Name: EffectAsk,
		Effects: []core.EffectSpec{{
			Kind:          EffectAsk,
			DefaultTarget: "task",
			Description:   "ask a person a question via tracker and notification channels",
			Args: map[string]core.ArgSpec{
				"question":    {Type: core.ArgString, Description: "question text"},
				"question_id": {Type: core.ArgString, Description: "stable question identifier"},
				"channels":    {Type: core.ArgStringList, Description: "comma-separated channel names"},
				"slot":        {Type: core.ArgString, Description: "optional comment slot"},
				"recipient":   {Type: core.ArgString, Description: "target recipient login"},
				"title":       {Type: core.ArgString, Description: "question title"},
			},
			NaturalKey: naturalKey,
		}},
		FactNamespaces: []string{EffectAsk},
		Events: []core.EventSpec{{Kind: EventAskRequested, Description: "an agent asked a person a question",
			Data: map[string]string{"question": "text", "question_id": "id", "asked_at": "time", "channels": "channels", "slot": "slot", "recipient": "person", "title": "title", "node": "asking node"}}},
		Rules: []core.RawRule{{
			ID:   "ask:send",
			On:   []string{EventAskRequested},
			When: `event.question != ""`,
			Do: []map[string]any{{
				EffectAsk: map[string]any{
					"question":      "$event.question",
					"question_id":   "$event.question_id",
					"asked_at":      "$event.asked_at",
					"channels":      "$event.channels",
					"slot":          "$event.slot",
					"recipient":     "$event.recipient",
					"title":         "$event.title",
					"node":          "$event.node",
					"task_assignee": "$task.assignee",
					"task_title":    "$task.title",
					"task_url":      "$task.url",
				},
			}},
		}},
		Validate:  validateAsk,
		Extension: newExtension,
	})
	return nil
}

func naturalKey(eff core.Effect, _ core.Facts, ev core.Event) string {
	qid := trackerkit.Str(eff.Args["question_id"])
	if qid == "" {
		qid = ev.Key
	}
	return core.EffectKey(EffectAsk, eff.Target.Tracker, eff.Target.ID, qid)
}

func hasExplicitAskEffect(fc core.FactoryConfig) bool {
	for name, ec := range fc.Effects {
		adapter := ec.Adapter
		if adapter == "" {
			adapter = name
		}
		if adapter == EffectAsk {
			return true
		}
	}
	return false
}

func newExtension(cw *core.CompiledWorkflow, _ *core.Registry) (core.Extension, error) {
	ext := core.Extension{Facts: factProvider{}}
	if !hasExplicitAskEffect(cw.Definition.Factory) {
		h, err := New(EffectAsk, nil)
		if err != nil {
			return core.Extension{}, err
		}
		ext.Effects = h
		ext.Value = h
	}
	return ext, nil
}

const maxDedupEntries = 4096

// Handler applies EffectAsk by posting to the task's tracker and/or notification channels.
// It is safe for concurrent use by several goroutines.
type Handler struct {
	name     string
	defaults askkit.AskPolicy

	dedup *notifications.Dedup
}

var _ core.EffectHandler = (*Handler)(nil)

// New builds an ask Handler with defaults parsed from cfg.
func New(name string, cfg map[string]any) (*Handler, error) {
	pol, err := askkit.ParseAskPolicy(cfg, askkit.DefaultAskPolicy())
	if err != nil {
		return nil, fmt.Errorf("ask: %w", err)
	}
	return &Handler{
		name:     name,
		defaults: pol,
		dedup:    notifications.NewDedup(),
	}, nil
}

func (h *Handler) Name() string    { return h.name }
func (h *Handler) Kinds() []string { return []string{EffectAsk} }

// Apply sends the question to each target channel ("tracker" posts a marked comment via the
// task's Tracker; every other channel routes through the notifications handler).
func (h *Handler) Apply(ctx context.Context, eff core.Effect) error {
	disp := core.EffectDispatcherFrom(ctx)
	if disp == nil {
		return fmt.Errorf("ask: missing effect dispatcher in context")
	}
	question := redact.String(trackerkit.Str(eff.Args["question"]))
	if question == "" {
		return fmt.Errorf("ask: question is required")
	}
	channels := parseChannelsArg(eff.Args["channels"])
	if len(channels) == 0 {
		channels = append([]string(nil), h.defaults.Channels...)
	}
	if len(channels) == 0 {
		return fmt.Errorf("ask: at least one channel is required")
	}

	qid := trackerkit.Str(eff.Args["question_id"])
	if qid == "" {
		qid = eff.Key
	}
	askedAt := trackerkit.Str(eff.Args["asked_at"])
	if askedAt == "" {
		askedAt = disp.Now().UTC().Format(time.RFC3339)
	}
	node := trackerkit.Str(eff.Args["node"])
	title := redact.String(firstNonEmpty(trackerkit.Str(eff.Args["title"]), h.defaults.Title, askkit.DefaultAskTitle))
	recipient := firstNonEmpty(
		trackerkit.Str(eff.Args["recipient"]),
		h.defaults.Recipient,
		trackerkit.Str(eff.Args["task_assignee"]),
		disp.FactoryOwner(),
	)
	taskTitle := trackerkit.Str(eff.Args["task_title"])
	taskURL := trackerkit.Str(eff.Args["task_url"])

	for _, ch := range channels {
		dedupKey := ""
		if eff.Key != "" {
			dedupKey = eff.Key + "|" + ch
		}
		if !h.dedup.Reserve(dedupKey) {
			continue
		}
		var err error
		if ch == ChannelTracker {
			err = h.sendTracker(ctx, disp, eff, askkit.AskMarker{
				ID: qid, At: askedAt, Channels: channels, Node: node,
			}, question)
		} else {
			err = h.sendNotification(ctx, disp, eff, ch, recipient, title, formatNotifyText(eff.Target.ID, taskTitle, taskURL, question), qid)
		}
		if err != nil {
			h.dedup.Release(dedupKey)
			return err
		}
	}
	return nil
}

func (h *Handler) sendTracker(ctx context.Context, disp core.EffectDispatcher, eff core.Effect, marker askkit.AskMarker, question string) error {
	body := askkit.FormatAskComment(marker, question)
	commentEff := core.Effect{
		Key:    core.EffectKey(trackerkit.EffectCommentPut, eff.Target.Tracker, eff.Target.ID, marker.ID),
		Kind:   trackerkit.EffectCommentPut,
		Target: eff.Target,
		Args:   map[string]any{"body": body},
	}
	if err := disp.DispatchEffect(ctx, commentEff); err != nil {
		return fmt.Errorf("ask: post tracker comment on %s/%s: %w", eff.Target.Tracker, eff.Target.ID, err)
	}
	return nil
}

func (h *Handler) sendNotification(ctx context.Context, disp core.EffectDispatcher, eff core.Effect, ch, recipient, title, text, qid string) error {
	if !disp.HasHandler(notifications.EffectNotify) {
		return fmt.Errorf("ask: notification channel %q requires notifications to be configured", ch)
	}
	notifyEff := core.Effect{
		Key:    core.EffectKey(notifications.EffectNotify, eff.Target.Tracker, eff.Target.ID, qid, ch),
		Kind:   notifications.EffectNotify,
		Target: eff.Target,
		Args: map[string]any{
			"channel":   ch,
			"recipient": recipient,
			"title":     title,
			"text":      text,
		},
	}
	if err := disp.DispatchEffect(ctx, notifyEff); err != nil {
		return fmt.Errorf("ask: notify via %q: %w", ch, err)
	}
	return nil
}

func formatNotifyText(taskID, taskTitle, taskURL, question string) string {
	var b strings.Builder
	if taskID != "" || taskTitle != "" {
		b.WriteString("Task")
		if taskID != "" {
			b.WriteString(" #")
			b.WriteString(taskID)
		}
		if taskTitle != "" {
			b.WriteString(": ")
			b.WriteString(taskTitle)
		}
		b.WriteString("\n")
	}
	if taskURL != "" {
		b.WriteString(taskURL)
		b.WriteString("\n")
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	b.WriteString(question)
	return b.String()
}

func parseChannelsArg(raw any) []string {
	switch v := raw.(type) {
	case string:
		return askkit.ParseChannels(v)
	case []string:
		return askkit.ParseChannels(strings.Join(v, ","))
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, fmt.Sprint(item))
		}
		return askkit.ParseChannels(strings.Join(parts, ","))
	default:
		return nil
	}
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// factProvider exposes `ask.*` facts parsed from tracker comments.
type factProvider struct{}

func (factProvider) Name() string      { return EffectAsk }
func (factProvider) Namespace() string { return EffectAsk }

func (factProvider) Read(_ context.Context, _ string, _ core.EnvironmentSpec, _ core.TaskRef, current core.Facts) (any, error) {
	m, ok := askkit.LatestAskMarker(trackerkit.Comments(current.Task))
	chs := m.Channels
	if chs == nil {
		chs = []string{}
	}
	return map[string]any{
		"notified":    ok,
		"question_id": m.ID,
		"asked_at":    m.At,
		"channels":    chs,
		"node":        m.Node,
	}, nil
}

// Watched implements core.Watcher: the facts come from the comments of the task alone.
func (factProvider) Watched(string, core.Facts) ([]core.TaskRef, bool) { return nil, true }

func validateAsk(cw *core.CompiledWorkflow, _ *core.Registry, _ string) []error {
	def := cw.Definition
	var errs []error
	if _, err := askkit.ResolveFactoryAskPolicy(def); err != nil {
		errs = append(errs, err)
	}
	for roleName := range runtimekit.Config(def).Roles {
		if _, err := askkit.ResolveRoleAskPolicy(def, roleName); err != nil {
			errs = append(errs, err)
		}
	}

	configuredChannels := map[string]bool{}
	nc, err := notifications.Of(def.Factory)
	if err != nil {
		errs = append(errs, err)
	}
	if nc != nil {
		for ch := range nc.Channels {
			configuredChannels[ch] = true
		}
	}

	for nodeName, node := range def.Workflow.Nodes {
		envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
		if len(envs) == 0 {
			envs = []string{""}
		}
		seenPolicyErr := map[string]bool{}
		for _, envName := range envs {
			pol, err := askkit.ResolveAskPolicy(def, envName, nodeName)
			if err != nil {
				if !seenPolicyErr[err.Error()] {
					seenPolicyErr[err.Error()] = true
					errs = append(errs, fmt.Errorf("node %q: %w", nodeName, err))
				}
				continue
			}
			if !pol.Enabled {
				continue
			}
			for _, ch := range pol.Channels {
				if ch == ChannelTracker {
					continue
				}
				if !configuredChannels[ch] {
					msg := fmt.Sprintf("node %q: ask channel %q is not configured under notifications.channels", nodeName, ch)
					if !seenPolicyErr[msg] {
						seenPolicyErr[msg] = true
						errs = append(errs, fmt.Errorf("%s", msg))
					}
				}
			}
			if pol.WaitTimeout > 0 && !slices.Contains(pol.Channels, ChannelTracker) {
				msg := fmt.Sprintf("node %q: ask wait_timeout %s requires %q in ask channels", nodeName, askkit.FormatDuration(pol.WaitTimeout), ChannelTracker)
				if !seenPolicyErr[msg] {
					seenPolicyErr[msg] = true
					errs = append(errs, fmt.Errorf("%s", msg))
				}
			}
			if pol.FallbackOutcome != "" && len(node.Outcomes) > 0 {
				if _, ok := node.Outcomes[pol.FallbackOutcome]; !ok {
					msg := fmt.Sprintf("node %q: ask fallback_outcome %q is not a declared outcome", nodeName, pol.FallbackOutcome)
					if !seenPolicyErr[msg] {
						seenPolicyErr[msg] = true
						errs = append(errs, fmt.Errorf("%s", msg))
					}
				}
			}
		}
	}
	return errs
}
