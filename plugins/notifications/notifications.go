// Package notifications provides the "notify" effect handler and declares the
// pluggable Channel slot ("notifications.channel"). Transport plugins such as
// plugins/slack or future email/telegram plugins register Channel factories into
// that slot without duplicating argument parsing, secret redaction, or dedup.
package notifications

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"sort"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
)

//go:embed doc.md
var docMD string

// ChannelSlot is the Registry slot name for pluggable notification channels.
const ChannelSlot = "notifications.channel"

// EffectNotify is the effect kind handled by this plugin.
const EffectNotify = "notify"

// Message is the redacted payload delivered by a Channel.
type Message struct {
	Key       string `json:"key,omitempty"`
	Channel   string `json:"channel,omitempty"`
	Recipient string `json:"recipient"`
	Title     string `json:"title"`
	Text      string `json:"text"`
}

// Channel delivers one notification message over a specific transport (Slack, email, etc.).
// Implementations must be safe for concurrent use by several goroutines.
type Channel interface {
	Name() string
	Send(ctx context.Context, msg Message) error
}

// ChannelFactory constructs a Channel from its per-channel config map.
type ChannelFactory func(name string, cfg map[string]any) (Channel, error)

// RegisterChannel registers a ChannelFactory into the notifications.channel slot on reg.
func RegisterChannel(r *core.Registry, name string, fn ChannelFactory) {
	core.ProvideSlot(r, ChannelSlot, name, fn)
}

// ListChannels returns the sorted names of all registered notification channels on reg.
func ListChannels(r *core.Registry) []string {
	return core.ListSlot(r, ChannelSlot)
}

// Plugin registers the "notifications" effect handler, EffectSpec, and Engine extension for notify.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "notifications" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterEffectHandler("notifications", func(name string, cfg map[string]any) (core.EffectHandler, error) {
		return New(name, cfg, r)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindEffectHandler, Name: "notifications", ConfigPath: "factory.yaml: notifications",
		Summary: "Routes notify effects to named channels with redaction and dedup.",
		Doc:     docMD,
	})
	r.RegisterDomain(core.Domain{
		Name:     "notifications",
		Sections: []string{Section},
		Effects: []core.EffectSpec{{
			Kind:          EffectNotify,
			DefaultTarget: "task",
			Description:   "send a notification to a configured channel",
			Args: map[string]core.ArgSpec{
				"channel":   {Type: core.ArgString, Description: "notification channel name"},
				"recipient": {Type: core.ArgString, Description: "recipient login or handle"},
				"title":     {Type: core.ArgString, Description: "notification title"},
				"text":      {Type: core.ArgString, Description: "notification body text"},
			},
			NeedsFrom: notifyNeeds,
			Optional:  true,
		}},
		Validate:  validateNotifications,
		Extension: newExtension,
	})
	return nil
}

func notifyNeeds(def core.Definition, _ string) []string {
	nc, err := Of(def.Factory)
	if err != nil || nc == nil {
		return nil
	}
	var out []string
	for _, cfg := range nc.Channels {
		for _, k := range []string{"token_env", "webhook_env"} {
			if s, ok := cfg[k].(string); ok && s != "" {
				out = append(out, "secret:"+s)
			}
		}
		if raw, ok := cfg["url"].(string); ok && raw != "" {
			if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
				out = append(out, "egress:"+u.Hostname())
			}
		}
	}
	return out
}

func validateNotifications(cw *core.CompiledWorkflow, reg *core.Registry, _ string) []error {
	if cw == nil {
		return nil
	}
	nc, err := Of(cw.Definition.Factory)
	if err != nil {
		return []error{err}
	}
	if nc == nil {
		return nil
	}
	var errs []error
	for chName, chCfg := range nc.Channels {
		adapter := AdapterOf(chName, chCfg)
		if _, ok := core.LookupSlot[ChannelFactory](reg, ChannelSlot, adapter); !ok {
			errs = append(errs, fmt.Errorf("notification channel %q uses unknown adapter %q (registered: %v)", chName, adapter, ListChannels(reg)))
		}
	}
	if nc.DefaultChannel != "" {
		if _, ok := nc.Channels[nc.DefaultChannel]; !ok {
			errs = append(errs, fmt.Errorf("notifications: default_channel %q is not configured", nc.DefaultChannel))
		}
	}
	return errs
}

func newExtension(cw *core.CompiledWorkflow, reg *core.Registry) (core.Extension, error) {
	nc, err := Of(cw.Definition.Factory)
	if err != nil || nc == nil {
		return core.Extension{}, err
	}
	cfg := map[string]any{"default_channel": nc.DefaultChannel, "channels": ChannelsInDir(cw.Definition.Dir, nc.Channels)}
	h, err := New("notifications", cfg, reg)
	if err != nil {
		return core.Extension{}, err
	}
	return core.Extension{Effects: h, Value: h}, nil
}

// ChannelsInDir copies channels, giving each exec-style channel (one with a command) no dir of
// its own the definition dir, so its args resolve like every other definition path.
func ChannelsInDir(dir string, channels map[string]map[string]any) map[string]map[string]any {
	out := make(map[string]map[string]any, len(channels))
	for name, ch := range channels {
		cp := maps.Clone(ch)
		if cp == nil {
			cp = map[string]any{}
		}
		if _, hasCommand := cp["command"]; hasCommand && cp["dir"] == nil && dir != "" {
			cp["dir"] = dir
		}
		out[name] = cp
	}
	return out
}

// Handler routes notify effects to configured Channel plugins with redaction and key dedup.
type Handler struct {
	name           string
	defaultChannel string
	channels       map[string]Channel

	dedup *Dedup
}

// New builds a notification Handler from cfg ("default_channel", "channels") using channels registered on reg.
func New(name string, cfg map[string]any, reg *core.Registry) (*Handler, error) {
	h := &Handler{
		name:     name,
		channels: map[string]Channel{},
		dedup:    NewDedup(),
	}
	if cfg != nil {
		if dc, ok := cfg["default_channel"].(string); ok {
			h.defaultChannel = dc
		}
		if rawCh, ok := cfg["channels"].(map[string]map[string]any); ok {
			for chName, chCfg := range rawCh {
				if err := h.attachChannel(reg, chName, chCfg); err != nil {
					_ = h.Close()
					return nil, err
				}
			}
		} else if rawAny, ok := cfg["channels"].(map[string]any); ok {
			for chName, v := range rawAny {
				chCfg, _ := v.(map[string]any)
				if err := h.attachChannel(reg, chName, chCfg); err != nil {
					_ = h.Close()
					return nil, err
				}
			}
		}
	}
	if h.defaultChannel == "" && len(h.channels) == 1 {
		for k := range h.channels {
			h.defaultChannel = k
		}
	}
	if h.defaultChannel != "" {
		if _, ok := h.channels[h.defaultChannel]; !ok {
			_ = h.Close()
			return nil, fmt.Errorf("notifications: default_channel %q is not configured", h.defaultChannel)
		}
	}
	return h, nil
}

func (h *Handler) attachChannel(reg *core.Registry, chName string, chCfg map[string]any) error {
	adapter := chName
	if a, ok := chCfg["type"].(string); ok && a != "" {
		adapter = a
	}
	fn, ok := core.LookupSlot[ChannelFactory](reg, ChannelSlot, adapter)
	if !ok {
		return fmt.Errorf("notifications: unknown channel adapter %q (registered: %v)", adapter, ListChannels(reg))
	}
	ch, err := fn(chName, chCfg)
	if err != nil {
		return fmt.Errorf("notifications: init channel %q: %w", chName, err)
	}
	h.channels[chName] = ch
	return nil
}

// Close closes every channel that implements io.Closer; Engine.Close calls it.
func (h *Handler) Close() error {
	if h == nil {
		return nil
	}
	var errs []error
	for _, ch := range h.channels {
		if c, ok := ch.(io.Closer); ok {
			errs = append(errs, c.Close())
		}
	}
	return errors.Join(errs...)
}

func (h *Handler) Name() string    { return h.name }
func (h *Handler) Kinds() []string { return []string{EffectNotify} }

// Apply redacts secrets, deduplicates by eff.Key, and dispatches to the target channel(s).
func (h *Handler) Apply(ctx context.Context, eff core.Effect) (err error) {
	// Reserve the key before sending so a concurrent Apply of the same key does not send twice.
	if !h.dedup.Reserve(eff.Key) {
		return nil
	}
	defer func() {
		if err != nil {
			h.dedup.Release(eff.Key)
		}
	}()

	target := argString(eff.Args, "channel")
	if target == "" {
		target = h.defaultChannel
	}
	var dests []Channel
	if target != "" {
		ch, ok := h.channels[target]
		if !ok {
			return fmt.Errorf("notifications: channel %q not configured", target)
		}
		dests = []Channel{ch}
	} else {
		names := make([]string, 0, len(h.channels))
		for k := range h.channels {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			dests = append(dests, h.channels[k])
		}
	}
	if len(dests) == 0 {
		return fmt.Errorf("notifications: no channels configured for effect %s", eff.Key)
	}

	msg := Message{
		Key:       eff.Key,
		Channel:   target,
		Recipient: argString(eff.Args, "recipient"),
		Title:     redact.String(argString(eff.Args, "title")),
		Text:      redact.String(argString(eff.Args, "text")),
	}
	for _, ch := range dests {
		m := msg
		m.Channel = ch.Name()
		if err := ch.Send(ctx, m); err != nil {
			return fmt.Errorf("notifications: send via %q: %w", ch.Name(), err)
		}
	}
	return nil
}

func argString(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
