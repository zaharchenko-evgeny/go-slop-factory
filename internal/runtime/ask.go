package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const (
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
	if raw, ok := asMap(def.Factory.Defaults.Settings["ask"]); ok {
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
	if role, ok := def.Factory.Roles[roleName]; ok {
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
	fc := def.Factory
	env := fc.Environments[envName]
	node := def.Workflow.Nodes[nodeName]
	ag := fc.Agents[node.Agent]
	role := fc.Roles[ag.Role]
	layers := []struct {
		name string
		m    map[string]any
	}{
		{"defaults.settings.ask", fc.Defaults.Settings},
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
		p.Channels = defaultAskChannels(fc)
	}
	return p, nil
}

func defaultAskChannels(fc core.FactoryConfig) []string {
	var chs []string
	if fc.Notifications != nil && fc.Notifications.DefaultChannel != "" {
		chs = append(chs, fc.Notifications.DefaultChannel)
	}
	chs = append(chs, ChannelTracker)
	return chs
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

// AskPromptData exposes an AskPolicy as a template-friendly map for prompts and JSON output.
func AskPromptData(p AskPolicy, surface string) map[string]any {
	return map[string]any{
		"enabled":          p.Enabled,
		"channels":         p.Channels,
		"wait_timeout":     FormatDuration(p.WaitTimeout),
		"poll_interval":    FormatDuration(p.PollInterval),
		"fallback_outcome": p.FallbackOutcome,
		"example_cmd":      AskCommandExample(p, surface),
		"send_cmd":         AskSendExample(p, surface),
	}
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
		if m, ok := ParseAskMarker(comments[i].Body); ok {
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
			if m, ok := ParseAskMarker(comments[i].Body); ok && m.ID == questionID {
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

// RunContext stores the active run's target metadata written by `factory begin` so later
// agent-invoked commands such as `factory ask` do not need repeated --env/--task/--node flags.
type RunContext struct {
	Dir         string `json:"dir,omitempty"`
	Surface     string `json:"surface,omitempty"`
	Env         string `json:"env,omitempty"`
	Task        string `json:"task,omitempty"`
	Tracker     string `json:"tracker,omitempty"`
	Node        string `json:"node,omitempty"`
	LaunchStage string `json:"launch_stage,omitempty"`
}

// RunContextPath returns the path for storing RunContext for dir.
func RunContextPath(dir string) string {
	if p := os.Getenv("FACTORY_RUN_CONTEXT"); p != "" {
		return p
	}
	if out := os.Getenv("FACTORY_OUT"); out != "" {
		return filepath.Join(out, "run-context.json")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(os.TempDir(), "factory-run-context-"+hex.EncodeToString(sum[:6])+".json")
}

// WriteRunContext atomically writes rc for dir.
func WriteRunContext(dir string, rc RunContext) error {
	p := RunContextPath(dir)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("create run context dir: %w", err)
	}
	raw, err := json.Marshal(rc)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write run context: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("install run context: %w", err)
	}
	return nil
}

// ReadRunContext reads the RunContext previously saved for dir.
func ReadRunContext(dir string) (RunContext, error) {
	raw, err := os.ReadFile(RunContextPath(dir))
	if err != nil {
		return RunContext{}, err
	}
	var rc RunContext
	if err := json.Unmarshal(raw, &rc); err != nil {
		return RunContext{}, fmt.Errorf("parse run context: %w", err)
	}
	return rc, nil
}

// AskSocketRequest is posted from `factory ask` to a local driver's run-scoped Unix socket.
type AskSocketRequest struct {
	Event core.Event `json:"event"`
}

// AskSocketResponse is returned by the local driver's run-scoped Unix socket.
type AskSocketResponse struct {
	Applied int    `json:"applied,omitempty"`
	Error   string `json:"error,omitempty"`
}

// StartAskServer serves POST /ask over a run-scoped Unix domain socket so a running agent on
// the local surface can apply `ask.requested` immediately through the lock-holding driver.
func StartAskServer(ctx context.Context, outDir string, handle func(context.Context, core.Event) (int, error)) (string, func(), error) {
	sockPath := filepath.Join(outDir, "ask.sock")
	// Unix domain socket sun_path is capped at 104 bytes on macOS; fall back to TempDir when long.
	if outDir == "" || len(sockPath) >= 95 {
		var b [6]byte
		_, _ = rand.Read(b[:])
		sockPath = filepath.Join(os.TempDir(), "fask-"+hex.EncodeToString(b[:])+".sock")
	}
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return "", nil, fmt.Errorf("listen ask socket %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)

	mux := http.NewServeMux()
	mux.HandleFunc("/ask", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var req AskSocketRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(AskSocketResponse{Error: "decode request: " + err.Error()})
			return
		}
		applied, err := handle(r.Context(), req.Event)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(AskSocketResponse{Error: err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(AskSocketResponse{Applied: applied})
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()

	cleanup := func() {
		_ = srv.Close()
		_ = ln.Close()
		_ = os.Remove(sockPath)
	}
	return sockPath, cleanup, nil
}

// SendViaAskSocket posts ev to the local driver's run-scoped Unix socket.
func SendViaAskSocket(ctx context.Context, sockPath string, ev core.Event) (int, error) {
	body, err := json.Marshal(AskSocketRequest{Event: ev})
	if err != nil {
		return 0, err
	}
	tr := &http.Transport{
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(dialCtx, "unix", sockPath)
		},
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/ask", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("send via ask socket: %w", err)
	}
	defer resp.Body.Close()
	var out AskSocketResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return 0, fmt.Errorf("decode ask socket response: %w", err)
	}
	if resp.StatusCode != http.StatusOK || out.Error != "" {
		msg := out.Error
		if msg == "" {
			msg = resp.Status
		}
		return 0, errors.New(msg)
	}
	return out.Applied, nil
}
