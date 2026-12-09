package triggerkit

import (
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// EventWebhook is the event kind of an inbound webhook delivery (data: webhook, payload).
const EventWebhook = "webhook"

// SectionWebhooks is the factory.yaml key this kit owns.
const SectionWebhooks = "webhooks"

// WebhookConfig declares an inbound webhook endpoint.
type WebhookConfig struct {
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	APIKeyEnv   string `yaml:"api_key_env,omitempty" json:"api_key_env,omitempty"`
	Path        string `yaml:"path,omitempty" json:"path,omitempty"`
}

// Webhooks decodes the `webhooks` section of def; it is empty when the section is absent.
func Webhooks(def core.Definition) (map[string]WebhookConfig, error) {
	var out map[string]WebhookConfig
	if _, err := def.Factory.Section(SectionWebhooks, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ParseWebhookEvent builds a core.Event from a webhook delivery, lifting optional task_id,
// tracker, and environment keys when payload is a JSON object.
func ParseWebhookEvent(name string, payload any, key string, at time.Time) core.Event {
	ev := core.Event{
		Key:  key,
		Kind: EventWebhook,
		Data: map[string]any{"webhook": name, "payload": payload},
		At:   at,
	}
	if obj, ok := payload.(map[string]any); ok {
		if id, ok := obj["task_id"].(string); ok && id != "" {
			ev.Task.ID = id
		}
		if tr, ok := obj["tracker"].(string); ok && tr != "" {
			ev.Task.Tracker = tr
		}
		if env, ok := obj["environment"].(string); ok && env != "" {
			ev.Environment = env
		}
	}
	return ev
}
