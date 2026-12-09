// Package webhook posts redacted JSON to an HTTP endpoint, as a notification channel and as an effect handler.
package webhook

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
)

//go:embed doc_channel.md
var docChannelMD string

//go:embed doc_effect.md
var docEffectMD string

// EffectPost is the effect kind applied by the "webhook" effect handler.
const EffectPost = "webhook.post"

// Plugin registers the "webhook" notification channel and the "webhook" effect handler.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "webhook" }

func (plugin) Register(r *core.Registry) error {
	notifications.RegisterChannel(r, "webhook", NewChannel)
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindNotificationChannel, Name: "webhook", ConfigPath: "factory.yaml: notifications.channels.<name>",
		Summary: "POSTs notifications as JSON to a URL.",
		Doc:     docChannelMD,
	})
	r.RegisterEffectHandler("webhook", func(name string, cfg map[string]any) (core.EffectHandler, error) {
		return &Handler{name: name, poster: newPoster(cfg)}, nil
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindEffectHandler, Name: "webhook", ConfigPath: "factory.yaml: effects.<name>",
		Summary: "Applies webhook.post effects by POSTing redacted JSON.",
		Doc:     docEffectMD,
	})
	r.RegisterDomain(core.Domain{
		Name: "webhook",
		Effects: []core.EffectSpec{{
			Kind:          EffectPost,
			DefaultTarget: "task",
			Description:   "POST redacted JSON to a configured HTTP endpoint",
			Args: map[string]core.ArgSpec{
				"payload": {Type: core.ArgJSON, Description: "JSON payload to POST"},
				"url":     {Type: core.ArgString, Description: "override target URL"},
			},
			NeedsFrom: webhookNeeds,
		}},
	})
	return nil
}

func webhookNeeds(def core.Definition, _ string) []string {
	var out []string
	for name, ec := range def.Factory.Effects {
		adapter := ec.Adapter
		if adapter == "" {
			adapter = name
		}
		if adapter != "webhook" {
			continue
		}
		if tok, ok := ec.Config["token_env"].(string); ok && tok != "" {
			out = append(out, "secret:"+tok)
		}
		if raw, ok := ec.Config["url"].(string); ok && raw != "" {
			if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
				out = append(out, "egress:"+u.Hostname())
			}
		}
	}
	return out
}

// poster sends JSON to cfg["url"] with an optional Bearer token from cfg["token_env"] and cfg["headers"].
type poster struct {
	url, tokenEnv string
	headers       map[string]string
	client        *http.Client
}

func newPoster(cfg map[string]any) poster {
	p := poster{headers: map[string]string{}, client: &http.Client{Timeout: 15 * time.Second}}
	p.url, _ = cfg["url"].(string)
	p.tokenEnv, _ = cfg["token_env"].(string)
	switch h := cfg["headers"].(type) {
	case map[string]string:
		for k, v := range h {
			p.headers[k] = v
		}
	case map[string]any:
		for k, v := range h {
			p.headers[k] = fmt.Sprint(v)
		}
	}
	return p
}

func (p poster) post(ctx context.Context, url string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode webhook payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("build webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range p.headers {
		req.Header.Set(k, v)
	}
	if p.tokenEnv != "" {
		token := os.Getenv(p.tokenEnv)
		if token == "" {
			return fmt.Errorf("webhook: %s is not set", p.tokenEnv)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("post webhook %s: %w", redact.URL(url), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("webhook %s returned %s: %s", redact.URL(url), resp.Status, redact.String(string(bytes.TrimSpace(b))))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

// Channel delivers notifications.Message as JSON {key, channel, recipient, title, text}.
type Channel struct {
	name string
	poster
}

// NewChannel builds a webhook channel; cfg["url"] is required.
func NewChannel(name string, cfg map[string]any) (notifications.Channel, error) {
	p := newPoster(cfg)
	if p.url == "" {
		return nil, fmt.Errorf("webhook channel %q: url is required", name)
	}
	return &Channel{name: name, poster: p}, nil
}

func (c *Channel) Name() string { return c.name }

func (c *Channel) Send(ctx context.Context, msg notifications.Message) error {
	return c.post(ctx, c.url, map[string]string{
		"key":       msg.Key,
		"channel":   msg.Channel,
		"recipient": redact.String(msg.Recipient),
		"title":     redact.String(msg.Title),
		"text":      redact.String(msg.Text),
	})
}

// Handler applies webhook.post: it posts args["payload"] (or the remaining args) to args["url"] or cfg["url"].
type Handler struct {
	name string
	poster
}

func (h *Handler) Name() string    { return h.name }
func (h *Handler) Kinds() []string { return []string{EffectPost} }

func (h *Handler) Apply(ctx context.Context, eff core.Effect) error {
	url, _ := eff.Args["url"].(string)
	if url == "" {
		url = h.url
	}
	if url == "" {
		return fmt.Errorf("%s %s: url is required in args or handler config", EffectPost, eff.Key)
	}
	payload, ok := eff.Args["payload"]
	if !ok {
		rest := map[string]any{}
		for k, v := range eff.Args {
			if k != "url" {
				rest[k] = v
			}
		}
		payload = rest
	}
	return h.post(ctx, url, redact.Value(payload))
}
