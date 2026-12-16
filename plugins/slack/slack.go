// Package slack provides a Slack Workflow Builder webhook channel for plugins/notifications.
package slack

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
)

//go:embed doc.md
var docMD string

// Plugin registers the "slack" channel in plugins/notifications' ChannelSlot.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "slack" }

func (plugin) Register(r *core.Registry) error {
	notifications.RegisterChannel(r, "slack", NewChannel)
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindNotificationChannel, Name: "slack", ConfigPath: "factory.yaml: notifications.channels.<name>",
		Summary: "Posts notifications to a Slack Workflow Builder webhook.",
		Doc:     docMD,
	})
	return nil
}

type channel struct {
	name   string
	url    string
	client *http.Client
}

// NewChannel builds a Slack webhook channel from cfg["webhook_url"], falling back to SLACK_WEBHOOK_URL.
// A missing URL is tolerated until Send so read-only commands (deploy --plan, dry-run, ui) work without secrets.
func NewChannel(name string, cfg map[string]any) (notifications.Channel, error) {
	url, _ := cfg["webhook_url"].(string)
	if url == "" {
		url = os.Getenv("SLACK_WEBHOOK_URL")
	}
	return &channel{
		name:   name,
		url:    url,
		client: &http.Client{Timeout: 10 * time.Second},
	}, nil
}

func (c *channel) Name() string { return c.name }

type payload struct {
	Recipient string `json:"recipient"`
	Title     string `json:"title"`
	Text      string `json:"text"`
}

func (c *channel) Send(ctx context.Context, msg notifications.Message) error {
	targetURL := c.url
	if targetURL == "" || targetURL == "unset" {
		targetURL = os.Getenv("SLACK_WEBHOOK_URL")
	}
	if targetURL == "" || targetURL == "unset" {
		return fmt.Errorf("slack channel %q: webhook_url or SLACK_WEBHOOK_URL is required", c.name)
	}
	body, err := json.Marshal(payload{
		Recipient: msg.Recipient,
		Title:     redact.String(msg.Title),
		Text:      redact.String(msg.Text),
	})
	if err != nil {
		return fmt.Errorf("encode slack payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build slack request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("post slack webhook %s: %s", redact.URL(targetURL), redact.String(err.Error()))
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("slack webhook %s returned %s: %s", redact.URL(targetURL), resp.Status, redact.String(string(bytes.TrimSpace(b))))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}
