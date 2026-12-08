package slack_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/slack"
)

func TestSlackChannelPluginThroughNotifications(t *testing.T) {
	var received map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	reg := core.NewRegistry()
	if err := reg.Register(notifications.Plugin()); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(slack.Plugin()); err != nil {
		t.Fatal(err)
	}

	h, err := reg.NewEffectHandler("notifications", map[string]any{
		"default_channel": "slack",
		"channels": map[string]map[string]any{
			"slack": {"webhook_url": srv.URL},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	err = h.Apply(context.Background(), core.Effect{
		Key:  "notify:LME-1:blocked",
		Kind: notifications.EffectNotify,
		Args: map[string]any{
			"recipient": "evgenii@jetbrains.com",
			"title":     "LME-1 needs review",
			"text":      "Please check PR #42",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if received["recipient"] != "evgenii@jetbrains.com" || received["title"] != "LME-1 needs review" {
		t.Fatalf("unexpected slack payload: %+v", received)
	}
}
