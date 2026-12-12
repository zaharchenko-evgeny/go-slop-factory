package execplugin

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/logs"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

//go:embed doc.md
var docMD string

const adapterName = "exec"

type plugin struct{}

// Plugin registers the "exec" stdio JSON-RPC adapter across Tracker, VCS,
// EffectHandler, notifications.Channel and EventSource without changing core/.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "exec" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterTracker(adapterName, func(name string, cfg core.ProviderConfig) (core.Tracker, error) {
		tcfg, err := trackerkit.ParseConfig(cfg)
		if err != nil {
			return nil, err
		}
		extra := tcfg.Extra
		if len(extra) == 0 {
			extra = cfg.Config
		}
		return NewTracker(name, extra)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindTracker, Name: adapterName, ConfigPath: "factory.yaml: trackers.<name>",
		Summary: "Tracker backed by an external stdio JSON-RPC program.",
		Doc:     docMD,
	})
	vcs.RegisterAdapter(r, adapterName, func(name string, cfg vcs.Config) (vcs.VCS, error) {
		extra := cfg.Extra
		if len(extra) == 0 {
			extra = cfg.Raw
		}
		return NewVCS(name, extra)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindVCS, Name: adapterName, ConfigPath: "factory.yaml: vcs.<name>",
		Summary: "VCS backed by an external stdio JSON-RPC program.",
		Doc:     docMD,
	})
	r.RegisterDomain(core.Domain{Name: "exec", EventsFrom: declaredEvents})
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
	core.RegisterEventSource(r, adapterName, func(_ core.Definition, cfg map[string]any) (core.EventSource, error) {
		raw, ok := cfg["exec_event_source"]
		if !ok {
			return nil, nil
		}
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("event source %q: exec_event_source must be a map, got %T", adapterName, raw)
		}
		return NewEventSource(m)
	})
	core.RegisterEventProducer(r, adapterName, func(def core.Definition, envName string, extra map[string]any) []string {
		var out []string
		if src, ok := extra["exec_event_source"].(map[string]any); ok {
			out = append(out, stringSlice(src["events"])...)
		}
		if trackerkit.EnvTrackerAdapter(def, envName) == adapterName {
			out = append(out, core.EventStageChanged)
			if tr, ok := def.Factory.Trackers[def.Factory.Environments[envName].Tracker]; ok {
				out = append(out, stringSlice(tr.Config["events"])...)
			}
		}
		return out
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindEventSource, Name: adapterName, ConfigPath: "factory.yaml: surfaces.<name>.extra.exec_event_source",
		Summary: "Event source that polls an external stdio JSON-RPC program.",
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

type wireTaskFacts struct {
	core.TaskFacts
	Body                     string                       `json:"body,omitempty"`
	State                    string                       `json:"state,omitempty"`
	Labels                   []string                     `json:"labels,omitempty"`
	Assignee                 string                       `json:"assignee,omitempty"`
	Blockers                 []string                     `json:"blockers,omitempty"`
	Children                 []string                     `json:"children,omitempty"`
	BlockersClosed           *bool                        `json:"blockers_closed,omitempty"`
	ChildrenClosed           *bool                        `json:"children_closed,omitempty"`
	Comments                 []trackerkit.Comment         `json:"comments,omitempty"`
	LastHumanCommentAfterBot *bool                        `json:"last_human_comment_after_bot,omitempty"`
	History                  []trackerkit.StageTransition `json:"history,omitempty"`
}

func (t *Tracker) ReadTask(ctx context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	var raw wireTaskFacts
	err := t.client.Call(ctx, "tracker.read_task", map[string]any{"ref": ref}, &raw)
	out := raw.TaskFacts
	if out.Tracker == "" {
		out.Tracker = t.name
	}
	if out.Fields == nil {
		out.Fields = map[string]string{}
	}
	// Preserve backward compatibility with external tracker binaries returning flat legacy fields.
	if len(out.Data) == 0 && (raw.Body != "" || raw.State != "" || len(raw.Labels) > 0 || raw.Assignee != "" ||
		len(raw.Blockers) > 0 || len(raw.Children) > 0 ||
		raw.BlockersClosed != nil || raw.ChildrenClosed != nil || len(raw.Comments) > 0 ||
		raw.LastHumanCommentAfterBot != nil || len(raw.History) > 0) {
		info := trackerkit.TaskInfo{
			Body:     raw.Body,
			State:    raw.State,
			Labels:   raw.Labels,
			Assignee: raw.Assignee,
			Blockers: raw.Blockers,
			Children: raw.Children,
			Comments: raw.Comments,
			History:  raw.History,
		}
		if raw.BlockersClosed != nil {
			info.BlockersClosed = *raw.BlockersClosed
		}
		if raw.ChildrenClosed != nil {
			info.ChildrenClosed = *raw.ChildrenClosed
		}
		if raw.LastHumanCommentAfterBot != nil {
			info.LastHumanCommentAfterBot = *raw.LastHumanCommentAfterBot
		}
		trackerkit.SetTaskData(&out, info)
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
	for i := range out {
		if out[i].Task.Tracker == "" && out[i].Task.ID != "" {
			out[i].Task.Tracker = t.name
		}
	}
	return out, err
}

var _ core.TaskCreator = (*Tracker)(nil)

func (t *Tracker) CreateTask(ctx context.Context, spec core.NewTaskSpec) (core.TaskRef, error) {
	if spec.Title == "" {
		return core.TaskRef{}, fmt.Errorf("tracker %s: create task requires a title", t.name)
	}
	var ref core.TaskRef
	if err := t.client.Call(ctx, "tracker.create_task", map[string]any{"spec": spec}, &ref); err != nil {
		return core.TaskRef{}, err
	}
	if ref.Tracker == "" {
		ref.Tracker = t.name
	}
	return ref, nil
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

func (v *VCS) ReadPR(ctx context.Context, repo core.RepoSpec, branch string) (*vcs.PRFacts, error) {
	var out *vcs.PRFacts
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
	client *Client
}

func NewEffectHandler(name string, raw map[string]any) (*EffectHandler, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("effect handler %q: %w", name, err)
	}
	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &EffectHandler{name: name, client: c}, nil
}

// Kinds is the default the engine routes when the effects: entry names no kinds; the entry's kinds replace it.
func (h *EffectHandler) Kinds() []string { return []string{logs.EffectLogPut} }
func (h *EffectHandler) Name() string    { return h.name }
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

// --- EventSource adapter ---

const defaultPollInterval = 30 * time.Second

// EventSource polls an external program with event_source.poll and emits the events it returns.
type EventSource struct {
	pollInterval time.Duration
	client       *Client
}

// NewEventSource builds the exec event source from the exec_event_source map; poll_interval defaults to 30s.
func NewEventSource(raw map[string]any) (*EventSource, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("event source %q: %w", adapterName, err)
	}
	interval := defaultPollInterval
	if s, ok := raw["poll_interval"].(string); ok && s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("event source %q: invalid poll_interval %q", adapterName, s)
		}
		interval = d
	}
	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &EventSource{pollInterval: interval, client: c}, nil
}

func (s *EventSource) Name() string { return adapterName }

// Run polls until ctx ends, then closes the program. The first poll asks for events since Run began,
// and since advances only after a poll whose events were all stored, so a failed poll or emit is retried
// over the same window.
func (s *EventSource) Run(ctx context.Context, emit func(core.Event) error) error {
	defer s.client.Close()
	since := time.Now().UTC()
	t := time.NewTicker(s.pollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		began := time.Now().UTC()
		var events []core.Event
		if err := s.client.Call(ctx, "event_source.poll", map[string]any{"since": since}, &events); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			log.Printf("event source %s: poll: %v", adapterName, err)
			continue
		}
		stored := true
		for _, ev := range events {
			if err := emit(ev); err != nil {
				log.Printf("event source %s: store event %s: %v", adapterName, ev.Key, err)
				stored = false
				break
			}
		}
		if stored {
			since = began
		}
	}
}

// declaredEvents lists the kinds an exec event source says it emits: exec_event_source.events.
func declaredEvents(def core.Definition) []core.EventSpec {
	var out []core.EventSpec
	for _, sc := range def.Factory.Surfaces {
		extra, _ := sc.Config["extra"].(map[string]any)
		src, _ := extra["exec_event_source"].(map[string]any)
		for _, k := range stringSlice(src["events"]) {
			out = append(out, core.EventSpec{Kind: k, Description: "emitted by the exec event source"})
		}
	}
	return out
}
