package notifications_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
)

type memChannel struct {
	name string
	msgs []notifications.Message
	fail bool
}

func (m *memChannel) Name() string { return m.name }
func (m *memChannel) Send(_ context.Context, msg notifications.Message) error {
	if m.fail {
		return errors.New("boom")
	}
	m.msgs = append(m.msgs, msg)
	return nil
}

func TestNotificationsPluginRoutesRedactsAndDeduplicates(t *testing.T) {
	reg := core.NewRegistry()
	if err := reg.Register(notifications.Plugin()); err != nil {
		t.Fatal(err)
	}
	chSlack := &memChannel{name: "slack"}
	chEmail := &memChannel{name: "email"}
	notifications.RegisterChannel(reg, "slack", func(string, map[string]any) (notifications.Channel, error) {
		return chSlack, nil
	})
	notifications.RegisterChannel(reg, "email", func(string, map[string]any) (notifications.Channel, error) {
		return chEmail, nil
	})

	h, err := reg.NewEffectHandler("notifications", map[string]any{
		"default_channel": "slack",
		"channels": map[string]map[string]any{
			"slack": {},
			"email": {},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	eff := core.Effect{
		Key:  "notify:task:1:blocked",
		Kind: notifications.EffectNotify,
		Args: map[string]any{
			"recipient": "owner@example.com",
			"title":     "Blocked with token ghp_1234567890abcdef1234567890abcdef1234",
			"text":      "Authorization: Bearer secret-jwt-token",
		},
	}

	// Failed send is not deduplicated.
	chSlack.fail = true
	if err := h.Apply(context.Background(), eff); err == nil {
		t.Fatal("expected error when channel fails")
	}
	chSlack.fail = false

	// Retry delivers once and redacts secrets.
	if err := h.Apply(context.Background(), eff); err != nil {
		t.Fatal(err)
	}
	if err := h.Apply(context.Background(), eff); err != nil {
		t.Fatal(err)
	}
	if len(chSlack.msgs) != 1 {
		t.Fatalf("want 1 deduplicated slack message, got %d", len(chSlack.msgs))
	}
	if strings.Contains(chSlack.msgs[0].Title, "1234567890") || strings.Contains(chSlack.msgs[0].Text, "secret-jwt-token") {
		t.Fatalf("expected secret redaction, got %+v", chSlack.msgs[0])
	}

	// Explicit channel override routes to email instead of default slack.
	emailEff := core.Effect{
		Key:  "notify:task:1:email",
		Kind: notifications.EffectNotify,
		Args: map[string]any{
			"channel":   "email",
			"recipient": "owner@example.com",
			"title":     "Done",
			"text":      "Merged",
		},
	}
	if err := h.Apply(context.Background(), emailEff); err != nil {
		t.Fatal(err)
	}
	if len(chEmail.msgs) != 1 || chEmail.msgs[0].Channel != "email" {
		t.Fatalf("expected routing to email channel, got %+v", chEmail.msgs)
	}
}

func TestOfDecodesSection(t *testing.T) {
	fc := core.FactoryConfig{Config: map[string]any{notifications.Section: map[string]any{
		"default_channel": "chat",
		"channels":        map[string]any{"chat": map[string]any{"type": "slack"}},
	}}}
	nc, err := notifications.Of(fc)
	if err != nil || nc == nil || nc.DefaultChannel != "chat" || notifications.AdapterOf("chat", nc.Channels["chat"]) != "slack" {
		t.Fatalf("Of = %+v, %v", nc, err)
	}
	if none, err := notifications.Of(core.FactoryConfig{}); none != nil || err != nil {
		t.Fatalf("absent section = %v, %v", none, err)
	}
	if _, err := notifications.Of(core.FactoryConfig{Config: map[string]any{notifications.Section: []any{"x"}}}); err == nil {
		t.Fatal("want decode error for a list")
	}
}

func TestDecodeBinding(t *testing.T) {
	type target struct {
		ID   string `yaml:"id"`
		Flag bool   `yaml:"flag"`
	}

	var got target
	if ok, err := notifications.DecodeBinding(nil, "air", &got); ok || err != nil {
		t.Fatalf("nil channel = %v, %v", ok, err)
	}
	if ok, err := notifications.DecodeBinding(map[string]any{"type": "slack"}, "air", &got); ok || err != nil {
		t.Fatalf("absent binding = %v, %v", ok, err)
	}
	if ok, err := notifications.DecodeBinding(map[string]any{"air": nil}, "air", &got); ok || err != nil {
		t.Fatalf("nil binding = %v, %v", ok, err)
	}
	if ok, err := notifications.DecodeBinding(map[string]any{"air": map[string]any{}}, "air", &got); !ok || err != nil || got != (target{}) {
		t.Fatalf("empty binding = %v, %v, %+v", ok, err, got)
	}
	if ok, err := notifications.DecodeBinding(map[string]any{"air": map[string]any{"id": "C1", "flag": true}}, "air", &got); !ok || err != nil || got != (target{ID: "C1", Flag: true}) {
		t.Fatalf("valid binding = %v, %v, %+v", ok, err, got)
	}
	if ok, err := notifications.DecodeBinding(map[string]any{"air": "scalar"}, "air", &got); !ok || err == nil {
		t.Fatalf("scalar binding = %v, %v; want error", ok, err)
	}
	if ok, err := notifications.DecodeBinding(map[string]any{"air": map[string]any{"unknown": 1}}, "air", &got); !ok || err == nil {
		t.Fatalf("unknown field = %v, %v; want error", ok, err)
	}
}

func TestChannelsInDirDefaultsExecChannelToTheDefinitionDir(t *testing.T) {
	got := notifications.ChannelsInDir("/def", map[string]map[string]any{
		"desktop": {"type": "exec", "command": "python3", "args": []any{"scripts/notify.py"}},
		"slack":   {"type": "slack", "token_env": "SLACK_TOKEN"},
		"own":     {"type": "exec", "command": "python3", "dir": "/elsewhere"},
	})
	if got["desktop"]["dir"] != "/def" {
		t.Fatalf("desktop dir = %v, want /def", got["desktop"]["dir"])
	}
	if _, ok := got["slack"]["dir"]; ok {
		t.Fatalf("slack got a dir: %v", got["slack"])
	}
	if got["own"]["dir"] != "/elsewhere" {
		t.Fatalf("an explicit dir must win, got %v", got["own"]["dir"])
	}
	if d := notifications.ChannelsInDir("/def", map[string]map[string]any{"none": nil})["none"]; d == nil || len(d) != 0 {
		t.Fatalf("a nil binding must stay empty, got %v", d)
	}
}
