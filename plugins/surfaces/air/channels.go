package air

import (
	"fmt"
	"maps"
	"slices"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
)

func validateAir(cw *core.CompiledWorkflow, reg *core.Registry, surfaceName string) []error {
	errs := validateChannelBindings(cw, reg, surfaceName)
	if cw != nil {
		errs = append(errs, validateAirResources(cw.Definition)...)
	}
	if cw == nil || !isAirSurface(cw, surfaceName) {
		return errs
	}
	sname := surfaceName
	if sname == "" {
		sname = cw.Definition.Factory.Surface
	}
	if sc, ok := cw.Definition.Factory.Surfaces[sname]; ok {
		var cfg Config
		if err := sc.Decode(&cfg); err == nil && cfg.ReconcileEnv != "" {
			if _, ok := cw.Definition.Factory.Environments[cfg.ReconcileEnv]; !ok {
				errs = append(errs, fmt.Errorf("surfaces.%s.reconcile_env: unknown environment %q", sname, cfg.ReconcileEnv))
			}
		}
	}
	for _, envName := range slices.Sorted(maps.Keys(cw.Definition.Factory.Environments)) {
		if n := len(cw.Definition.Factory.Environments[envName].WriteRepos()); n > 1 {
			errs = append(errs, fmt.Errorf("environment %q: air surface supports at most 1 writable repo (got %d)", envName, n))
		}
	}
	return errs
}

func isAirSurface(cw *core.CompiledWorkflow, surfaceName string) bool {
	if surfaceName == "" {
		surfaceName = cw.Definition.Factory.Surface
	}
	if sc, ok := cw.Definition.Factory.Surfaces[surfaceName]; ok {
		return sc.Type == Type
	}
	return surfaceName == Type
}

// channelBinding is the Air binding of a notification channel: notifications.channels.<name>.air.
type channelBinding struct {
	SlackChannelID  string `yaml:"slack_channel_id"`
	SlackUserID     string `yaml:"slack_user_id"`
	OutboundWebhook bool   `yaml:"outbound_webhook"`
}

func validateChannelBindings(cw *core.CompiledWorkflow, _ *core.Registry, _ string) []error {
	if cw == nil {
		return nil
	}
	nc, err := notifications.Of(cw.Definition.Factory)
	if err != nil || nc == nil {
		return nil
	}
	var errs []error
	slackCh := ""
	for _, name := range nc.ChannelNames() {
		ch := nc.Channel(name)
		if _, ok := ch["air_outbound"]; ok {
			errs = append(errs, fmt.Errorf("notifications.channels.%s.air_outbound moved to notifications.channels.%s.%s.outbound_webhook", name, name, Type))
		}
		if notifications.AdapterOf(name, ch) == "slack" {
			if _, ok := ch["channel_id"]; ok {
				errs = append(errs, fmt.Errorf("notifications.channels.%s.channel_id moved to notifications.channels.%s.%s.slack_channel_id", name, name, Type))
			}
			if _, ok := ch["user_id"]; ok {
				errs = append(errs, fmt.Errorf("notifications.channels.%s.user_id moved to notifications.channels.%s.%s.slack_user_id", name, name, Type))
			}
		}
		var b channelBinding
		ok, err := notifications.DecodeBinding(ch, Type, &b)
		if err != nil {
			errs = append(errs, fmt.Errorf("notifications.channels.%s.%s: %w", name, Type, err))
			continue
		}
		if !ok {
			continue
		}
		if b.OutboundWebhook && stringOf(ch["url"]) == "" {
			errs = append(errs, fmt.Errorf("notifications.channels.%s.%s.outbound_webhook requires notifications.channels.%s.url", name, Type, name))
		}
		if b.SlackChannelID != "" || b.SlackUserID != "" {
			if slackCh != "" {
				errs = append(errs, fmt.Errorf("notifications.channels.%s.%s: Slack notification already set by channel %q", name, Type, slackCh))
			} else {
				slackCh = name
			}
		}
	}
	return errs
}

// slackNotification returns the snapshot Slack notification declared in any channel's air block.
func slackNotification(def core.Definition) object {
	n, _ := notifications.Of(def.Factory) // a malformed section already failed validate
	for _, name := range n.ChannelNames() {
		var b channelBinding
		ok, err := notifications.DecodeBinding(n.Channel(name), Type, &b)
		if err != nil || !ok {
			continue
		}
		if b.SlackChannelID != "" {
			return object{"type": "SLACK", "config": object{"channelId": b.SlackChannelID}}
		}
		if b.SlackUserID != "" {
			return object{"type": "SLACK", "config": object{"userId": b.SlackUserID}}
		}
	}
	return nil
}

func outboundWebhooks(def core.Definition, raw []any) []webhook {
	var urls []string
	for _, w := range raw {
		switch v := w.(type) {
		case string:
			urls = append(urls, v)
		case map[string]any:
			if u, _ := v["url"].(string); u != "" {
				urls = append(urls, u)
			}
		}
	}
	n, _ := notifications.Of(def.Factory) // a malformed section already failed validate
	for _, name := range n.ChannelNames() {
		ch := n.Channel(name)
		var b channelBinding
		ok, err := notifications.DecodeBinding(ch, Type, &b)
		if err != nil || !ok || !b.OutboundWebhook {
			continue
		}
		if u := stringOf(ch["url"]); u != "" {
			urls = append(urls, u)
		}
	}
	out := []webhook{}
	for _, u := range dedupe(urls) {
		out = append(out, webhook{URL: u})
	}
	return out
}
