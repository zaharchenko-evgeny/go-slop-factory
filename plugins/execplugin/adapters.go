package execplugin

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
)

//go:embed doc.md
var docMD string

const adapterName = "exec"

type plugin struct{}

// Plugin registers the "exec" stdio JSON-RPC adapter across Tracker, VCS,
// EffectHandler, and notifications.Channel without changing core/.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "exec" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterTracker(adapterName, func(name string, cfg core.TrackerConfig) (core.Tracker, error) {
		return NewTracker(name, cfg.Extra)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindTracker, Name: adapterName, ConfigPath: "factory.yaml: trackers.<name>",
		Summary: "Tracker backed by an external stdio JSON-RPC program.",
		Doc:     docMD,
	})
	r.RegisterVCS(adapterName, func(name string, cfg core.VCSConfig) (core.VCS, error) {
		return NewVCS(name, cfg.Extra)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindVCS, Name: adapterName, ConfigPath: "factory.yaml: vcs.<name>",
		Summary: "VCS backed by an external stdio JSON-RPC program.",
		Doc:     docMD,
	})
	r.RegisterEffectHandler(adapterName, func(name string, cfg map[string]any) (core.EffectHandler, error) {
		return NewEffectHandler(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindEffectHandler, Name: adapterName, ConfigPath: "factory.yaml: effects.<name>",
		Summary: "Effect handler backed by an external stdio JSON-RPC program.",
		Doc:     docMD,
	})
	notifications.RegisterChannel(r, adapterName, func(name string, cfg map[string]any) (notifications.Channel, error) {
		return NewChannel(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindNotificationChannel, Name: adapterName, ConfigPath: "factory.yaml: notifications.channels.<name>",
		Summary: "Notification channel backed by an external stdio JSON-RPC program.",
		Doc:     docMD,
	})
	return nil
}

func parseConfig(raw map[string]any) (Config, error) {
	if raw == nil {
		return Config{}, fmt.Errorf("exec plugin config is required (need 'command')")
	}
	cmd, _ := raw["command"].(string)
	if cmd == "" {
		return Config{}, fmt.Errorf("exec plugin requires 'command'")
	}
	cfg := Config{
		Command: cmd,
		Args:    stringSlice(raw["args"]),
		Env:     stringSlice(raw["env"]),
	}
	if dir, ok := raw["dir"].(string); ok {
		cfg.Dir = dir
	}
	if t, ok := raw["timeout"].(string); ok && t != "" {
		d, err := time.ParseDuration(t)
		if err != nil {
			return Config{}, fmt.Errorf("exec plugin invalid timeout %q: %w", t, err)
		}
		cfg.Timeout = d
	}
	return cfg, nil
}

func stringSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		return append([]string(nil), s...)
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	default:
		return nil
	}
}

// --- Tracker adapter ---

type Tracker struct {
	name   string
	client *Client
}

func NewTracker(name string, raw map[string]any) (*Tracker, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("tracker %q: %w", name, err)
	}
	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &Tracker{name: name, client: c}, nil
}

func (t *Tracker) Name() string { return t.name }
func (t *Tracker) Close() error { return t.client.Close() }

func (t *Tracker) ReadTask(ctx context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	var out core.TaskFacts
	err := t.client.Call(ctx, "tracker.read_task", map[string]any{"ref": ref}, &out)
	if out.Tracker == "" {
		out.Tracker = t.name
	}
	return out, err
}

func (t *Tracker) ListActive(ctx context.Context, scope map[string]string) ([]core.TaskRef, error) {
	var out []core.TaskRef
	err := t.client.Call(ctx, "tracker.list_active", map[string]any{"scope": scope}, &out)
	for i := range out {
		if out[i].Tracker == "" {
			out[i].Tracker = t.name
		}
	}
	return out, err
}

func (t *Tracker) EnsureStages(ctx context.Context, stages []string) error {
	return t.client.Call(ctx, "tracker.ensure_stages", map[string]any{"stages": stages}, nil)
}

func (t *Tracker) Apply(ctx context.Context, eff core.Effect) error {
	return t.client.Call(ctx, "tracker.apply", map[string]any{"effect": eff}, nil)
}

func (t *Tracker) Poll(ctx context.Context, scope map[string]string, since time.Time) ([]core.Event, error) {
	var out []core.Event
	err := t.client.Call(ctx, "tracker.poll", map[string]any{"scope": scope, "since": since}, &out)
	return out, err
}

// --- VCS adapter ---

type VCS struct {
	name   string
	client *Client
}

func NewVCS(name string, raw map[string]any) (*VCS, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("vcs %q: %w", name, err)
	}
	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &VCS{name: name, client: c}, nil
}

func (v *VCS) Name() string { return v.name }
func (v *VCS) Close() error { return v.client.Close() }

func (v *VCS) ReadPR(ctx context.Context, repo core.RepoSpec, branch string) (*core.PRFacts, error) {
	var out *core.PRFacts
	err := v.client.Call(ctx, "vcs.read_pr", map[string]any{"repo": repo, "branch": branch}, &out)
	return out, err
}

func (v *VCS) PushBranch(ctx context.Context, worktree, branch string) (string, error) {
	var out struct {
		HeadSHA string `json:"head_sha"`
	}
	err := v.client.Call(ctx, "vcs.push_branch", map[string]any{"worktree": worktree, "branch": branch}, &out)
	return out.HeadSHA, err
}

func (v *VCS) Apply(ctx context.Context, eff core.Effect) error {
	return v.client.Call(ctx, "vcs.apply", map[string]any{"effect": eff}, nil)
}

// --- EffectHandler adapter ---

type EffectHandler struct {
	name   string
	kinds  []string
	client *Client
}

func NewEffectHandler(name string, raw map[string]any) (*EffectHandler, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("effect handler %q: %w", name, err)
	}
	kinds := stringSlice(raw["kinds"])
	if len(kinds) == 0 {
		kinds = []string{core.EffectLogPut}
	}
	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &EffectHandler{name: name, kinds: kinds, client: c}, nil
}

func (h *EffectHandler) Name() string    { return h.name }
func (h *EffectHandler) Kinds() []string { return append([]string(nil), h.kinds...) }
func (h *EffectHandler) Close() error    { return h.client.Close() }

func (h *EffectHandler) Apply(ctx context.Context, eff core.Effect) error {
	return h.client.Call(ctx, "effect.apply", map[string]any{"effect": eff}, nil)
}

// --- Notification Channel adapter ---

type Channel struct {
	name   string
	client *Client
}

func NewChannel(name string, raw map[string]any) (*Channel, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("notification channel %q: %w", name, err)
	}
	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &Channel{name: name, client: c}, nil
}

func (ch *Channel) Name() string { return ch.name }
func (ch *Channel) Close() error { return ch.client.Close() }

func (ch *Channel) Send(ctx context.Context, msg notifications.Message) error {
	return ch.client.Call(ctx, "channel.send", map[string]any{"message": msg}, nil)
}
