// Package askkit holds shared ask policy, tracker comment marker, prompt helper,
// and run-scoped Unix socket IPC types used by plugins/ask, surfaces, and host CLI.
package askkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const (
	EventAskRequested = "ask.requested"

	DefaultAskWaitTimeout     = 30 * time.Minute
	DefaultAskPollInterval    = 5 * time.Minute
	DefaultAskSlot            = "questions"
	DefaultAskTitle           = "Factory needs your input"
	DefaultAskFallbackOutcome = "ask"
	ChannelTracker            = "tracker"

	askMarkerPrefix = "<!-- factory:ask "
	askMarkerSuffix = " -->"
)

// AskPolicy is the resolved configuration for role-driven agent questions.
type AskPolicy struct {
	Enabled         bool          `json:"enabled"`
	Channels        []string      `json:"channels,omitempty"`
	WaitTimeout     time.Duration `json:"wait_timeout"`
	PollInterval    time.Duration `json:"poll_interval"`
	Slot            string        `json:"slot,omitempty"`
	Recipient       string        `json:"recipient,omitempty"`
	Title           string        `json:"title,omitempty"`
	FallbackOutcome string        `json:"fallback_outcome,omitempty"`
}

// DefaultAskPolicy returns the baseline ask policy before factory or role overrides.
func DefaultAskPolicy() AskPolicy {
	return AskPolicy{
		WaitTimeout:     DefaultAskWaitTimeout,
		PollInterval:    DefaultAskPollInterval,
		Slot:            DefaultAskSlot,
		Title:           DefaultAskTitle,
		FallbackOutcome: DefaultAskFallbackOutcome,
	}
}

// ParseChannels splits a comma-separated channel list, trimming whitespace and removing duplicates.
func ParseChannels(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		ch := strings.TrimSpace(part)
		if ch == "" || slices.Contains(out, ch) {
			continue
		}
		out = append(out, ch)
	}
	return out
}

// ParseAskPolicy overlays raw map keys onto base.
func ParseAskPolicy(raw map[string]any, base AskPolicy) (AskPolicy, error) {
	if len(raw) == 0 {
		return base, nil
	}
	p := base
	if v, ok := raw["enabled"]; ok {
		b, ok := v.(bool)
		if !ok {
			return AskPolicy{}, fmt.Errorf("ask.enabled must be a boolean")
		}
		p.Enabled = b
	}
	if v, ok := raw["channels"]; ok && v != nil {
		switch chs := v.(type) {
		case string:
			p.Channels = ParseChannels(chs)
		case []string:
			p.Channels = ParseChannels(strings.Join(chs, ","))
		case []any:
			parts := make([]string, 0, len(chs))
			for _, item := range chs {
				parts = append(parts, fmt.Sprint(item))
			}
			p.Channels = ParseChannels(strings.Join(parts, ","))
		default:
			return AskPolicy{}, fmt.Errorf("ask.channels must be a list or comma-separated string")
		}
	}
	if v, ok := raw["wait_timeout"]; ok && v != nil && fmt.Sprint(v) != "" {
		d, err := time.ParseDuration(fmt.Sprint(v))
		if err != nil {
			return AskPolicy{}, fmt.Errorf("ask.wait_timeout %q: %w", v, err)
		}
		if d < 0 {
			return AskPolicy{}, fmt.Errorf("ask.wait_timeout must not be negative")
		}
		p.WaitTimeout = d
	}
	if v, ok := raw["poll_interval"]; ok && v != nil && fmt.Sprint(v) != "" {
		d, err := time.ParseDuration(fmt.Sprint(v))
		if err != nil {
			return AskPolicy{}, fmt.Errorf("ask.poll_interval %q: %w", v, err)
		}
		if d <= 0 {
			return AskPolicy{}, fmt.Errorf("ask.poll_interval must be positive")
		}
		p.PollInterval = d
	}
	if v, ok := raw["slot"]; ok && v != nil {
		if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
			p.Slot = s
		}
	}
	if v, ok := raw["recipient"]; ok && v != nil {
		p.Recipient = strings.TrimSpace(fmt.Sprint(v))
	}
	if v, ok := raw["title"]; ok && v != nil {
		if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
			p.Title = s
		}
	}
	if v, ok := raw["fallback_outcome"]; ok && v != nil {
		if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
			p.FallbackOutcome = s
		}
	}
	return p, nil
}

func factoryAskEffectConfig(fc core.FactoryConfig) map[string]any {
	if ec, ok := fc.Effects["ask"]; ok {
		return ec.Config
	}
	for _, ec := range fc.Effects {
		if ec.Adapter == "ask" {
			return ec.Config
		}
	}
	return nil
}

func asMap(v any) (map[string]any, bool) {
	if v == nil {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

// ResolveFactoryAskPolicy returns the factory-level ask policy from effects.ask and defaults.settings.ask.
func ResolveFactoryAskPolicy(def core.Definition) (AskPolicy, error) {
	p := DefaultAskPolicy()
	var err error
	if cfg := factoryAskEffectConfig(def.Factory); len(cfg) > 0 {
		if p, err = ParseAskPolicy(cfg, p); err != nil {
			return AskPolicy{}, fmt.Errorf("effects.ask: %w", err)
		}
	}
	if raw, ok := asMap(runtimekit.Config(def).Defaults.Settings["ask"]); ok {
		if p, err = ParseAskPolicy(raw, p); err != nil {
			return AskPolicy{}, fmt.Errorf("defaults.settings.ask: %w", err)
		}
	}
	return p, nil
}

// ResolveRoleAskPolicy resolves the ask policy for one role (factory defaults + role.settings.ask).
func ResolveRoleAskPolicy(def core.Definition, roleName string) (AskPolicy, error) {
	p, err := ResolveFactoryAskPolicy(def)
	if err != nil {
		return AskPolicy{}, err
	}
	if role, ok := runtimekit.Config(def).Roles[roleName]; ok {
		if raw, ok := asMap(role.Settings["ask"]); ok {
			if p, err = ParseAskPolicy(raw, p); err != nil {
				return AskPolicy{}, fmt.Errorf("roles.%s.settings.ask: %w", roleName, err)
			}
		}
	}
	return p, nil
}

// ResolveAskPolicy resolves the effective ask policy for one node in envName using the standard
// settings inheritance chain (effects.ask -> defaults -> env -> role -> agent -> workflow -> node).
func ResolveAskPolicy(def core.Definition, envName, nodeName string) (AskPolicy, error) {
	p := DefaultAskPolicy()
	var err error
	if cfg := factoryAskEffectConfig(def.Factory); len(cfg) > 0 {
		if p, err = ParseAskPolicy(cfg, p); err != nil {
			return AskPolicy{}, fmt.Errorf("effects.ask: %w", err)
		}
	}
	rk := runtimekit.Config(def)
	env := def.Factory.Environments[envName]
	node := def.Workflow.Nodes[nodeName]
	ag, role := rk.AgentRole(node.Agent)
	layers := []struct {
		name string
		m    map[string]any
	}{
		{"defaults.settings.ask", rk.Defaults.Settings},
		{"environments." + envName + ".settings.ask", env.Settings},
		{"roles." + ag.Role + ".settings.ask", role.Settings},
		{"agents." + node.Agent + ".settings.ask", ag.Settings},
		{"workflow.settings.ask", def.Workflow.Settings.Extra},
		{"nodes." + nodeName + ".settings.ask", node.Settings},
	}
	for _, l := range layers {
		if raw, ok := asMap(l.m["ask"]); ok {
			if p, err = ParseAskPolicy(raw, p); err != nil {
				return AskPolicy{}, fmt.Errorf("%s: %w", l.name, err)
			}
		}
	}
	if len(p.Channels) == 0 {
		nc, err := notifications.Of(def.Factory)
		if err != nil {
			return AskPolicy{}, err
		}
		if nc != nil && nc.DefaultChannel != "" {
			p.Channels = append(p.Channels, nc.DefaultChannel)
		}
		p.Channels = append(p.Channels, ChannelTracker)
	}
	return p, nil
}

// AskCommandExample returns a ready-to-use `factory ask` example command for a role prompt or begin output.
func AskCommandExample(p AskPolicy, surface string) string {
	var b strings.Builder
	b.WriteString("factory")
	if surface != "" {
		b.WriteString(" --surface ")
		b.WriteString(surface)
	}
	b.WriteString(" ask")
	if len(p.Channels) > 0 {
		b.WriteString(" ")
		b.WriteString(strings.Join(p.Channels, ","))
	}
	b.WriteString(` "<question>"`)
	if p.WaitTimeout > 0 && slices.Contains(p.Channels, ChannelTracker) {
		b.WriteString(" --wait ")
		b.WriteString(FormatDuration(p.WaitTimeout))
	}
	return b.String()
}

// FormatDuration formats d cleanly, trimming trailing "0s" and "0m0s" suffixes (e.g. 30m0s -> 30m).
func FormatDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// AskSendExample returns a send-only `factory ask` example command (without --wait).
func AskSendExample(p AskPolicy, surface string) string {
	var b strings.Builder
	b.WriteString("factory")
	if surface != "" {
		b.WriteString(" --surface ")
		b.WriteString(surface)
	}
	b.WriteString(" ask")
	if len(p.Channels) > 0 {
		b.WriteString(" ")
		b.WriteString(strings.Join(p.Channels, ","))
	}
	b.WriteString(` "<question>"`)
	return b.String()
}

// AskMarker is the machine-readable metadata embedded in a tracker comment posted by `ask`.
type AskMarker struct {
	ID       string   `json:"id"`
	At       string   `json:"at"`
	Channels []string `json:"channels,omitempty"`
	Node     string   `json:"node,omitempty"`
}

// FormatAskComment renders a tracker comment body carrying m followed by question.
func FormatAskComment(m AskMarker, question string) string {
	raw, _ := json.Marshal(m)
	return askMarkerPrefix + string(raw) + askMarkerSuffix + "\n\n" + strings.TrimSpace(question)
}

// ParseAskMarker extracts an AskMarker from a tracker comment body.
func ParseAskMarker(body string) (AskMarker, bool) {
	start := strings.Index(body, askMarkerPrefix)
	if start < 0 {
		return AskMarker{}, false
	}
	rest := body[start+len(askMarkerPrefix):]
	end := strings.Index(rest, askMarkerSuffix)
	if end < 0 {
		return AskMarker{}, false
	}
	var m AskMarker
	if err := json.Unmarshal([]byte(strings.TrimSpace(rest[:end])), &m); err != nil || m.ID == "" {
		return AskMarker{}, false
	}
	return m, true
}

// LatestAskMarker returns the most recent AskMarker embedded in comments.
func LatestAskMarker(comments []trackerkit.Comment) (AskMarker, bool) {
	for i := len(comments) - 1; i >= 0; i-- {
		if m, ok := ParseAskMarker(comments[i].Body); ok && !comments[i].Outsider {
			return m, true
		}
	}
	return AskMarker{}, false
}

// HumanRepliesAfter returns non-bot comments posted after the question identified by questionID.
// When the question marker is present in comments, replies are every non-bot comment after its
// index (immune to clock skew). Otherwise it falls back to non-bot comments with CreatedAt > askedAt.
func HumanRepliesAfter(comments []trackerkit.Comment, questionID string, askedAt time.Time) []trackerkit.Comment {
	if questionID != "" {
		for i := len(comments) - 1; i >= 0; i-- {
			if m, ok := ParseAskMarker(comments[i].Body); ok && m.ID == questionID && !comments[i].Outsider {
				var out []trackerkit.Comment
				for _, c := range comments[i+1:] {
					if !c.IsBot {
						out = append(out, c)
					}
				}
				return out
			}
		}
	}
	if askedAt.IsZero() {
		return nil
	}
	var out []trackerkit.Comment
	for _, c := range comments {
		if !c.IsBot && !c.CreatedAt.IsZero() && c.CreatedAt.After(askedAt) {
			out = append(out, c)
		}
	}
	return out
}

// AskPath is where the socket of a run takes the questions of its agent.
const AskPath = "/ask"

// AskSocketRequest is posted from `factory ask` to the socket of its run.
type AskSocketRequest struct {
	Event core.Event `json:"event"`
}

// AskSocketResponse is what the driver answers.
type AskSocketResponse struct {
	Applied int    `json:"applied,omitempty"`
	Error   string `json:"error,omitempty"`
}

// AskHandler takes the questions SendViaAskSocket posts, so the driver, which holds the lock of the
// task, applies `ask.requested` at once.
func AskHandler(handle func(context.Context, core.Event) (int, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req AskSocketRequest
		var out AskSocketResponse
		err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
		if err == nil {
			out.Applied, err = handle(r.Context(), req.Event)
		}
		if err != nil {
			out.Error = err.Error()
		}
		_ = json.NewEncoder(w).Encode(out)
	})
}

// SendViaAskSocket posts ev to the driver through the socket of the run.
func SendViaAskSocket(ctx context.Context, sockPath string, ev core.Event) (int, error) {
	var out AskSocketResponse
	if err := runtimekit.PostRun(ctx, sockPath, AskPath, AskSocketRequest{Event: ev}, &out); err != nil {
		return 0, err
	}
	if out.Error != "" {
		return 0, errors.New(out.Error)
	}
	return out.Applied, nil
}
