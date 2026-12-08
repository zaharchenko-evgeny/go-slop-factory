package webhook

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
)

type captured struct {
	auth, team string
	body       map[string]any
}

func endpoint(t *testing.T, status int) (*httptest.Server, *[]captured) {
	t.Helper()
	var got []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(b, &body); err != nil {
			t.Errorf("body is not JSON: %s", b)
		}
		got = append(got, captured{auth: r.Header.Get("Authorization"), team: r.Header.Get("X-Team"), body: body})
		w.WriteHeader(status)
		_, _ = w.Write([]byte("boom"))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func registry(t *testing.T) *core.Registry {
	t.Helper()
	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestChannelPostsRedactedMessageWithAuth(t *testing.T) {
	srv, got := endpoint(t, http.StatusOK)
	t.Setenv("HOOK_TOKEN", "tok-123")
	fn, ok := core.LookupSlot[notifications.ChannelFactory](registry(t), notifications.ChannelSlot, "webhook")
	if !ok {
		t.Fatal("webhook channel not registered")
	}
	ch, err := fn("ops", map[string]any{"url": srv.URL, "token_env": "HOOK_TOKEN", "headers": map[string]any{"X-Team": "slop"}})
	if err != nil {
		t.Fatal(err)
	}
	err = ch.Send(context.Background(), notifications.Message{
		Key: "k1", Channel: "ops", Recipient: "@alice", Title: "Run failed", Text: "token ghp_abcdef123 leaked",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(*got) != 1 {
		t.Fatalf("got %d requests", len(*got))
	}
	c := (*got)[0]
	if c.auth != "Bearer tok-123" || c.team != "slop" {
		t.Fatalf("headers auth=%q team=%q", c.auth, c.team)
	}
	want := map[string]any{"key": "k1", "channel": "ops", "recipient": "@alice", "title": "Run failed", "text": "token ghp_[REDACTED] leaked"}
	for k, v := range want {
		if c.body[k] != v {
			t.Errorf("body[%s] = %v, want %v", k, c.body[k], v)
		}
	}
}

func TestChannelReportsHTTPErrorAndRequiresURL(t *testing.T) {
	srv, _ := endpoint(t, http.StatusInternalServerError)
	ch, err := NewChannel("ops", map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	err = ch.Send(context.Background(), notifications.Message{Title: "x"})
	if err == nil || !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want HTTP 500 with body", err)
	}
	if _, err := NewChannel("ops", map[string]any{}); err == nil {
		t.Fatal("channel without url accepted")
	}
}

func TestEffectHandlerPostsPayload(t *testing.T) {
	def, defGot := endpoint(t, http.StatusNoContent)
	custom, customGot := endpoint(t, http.StatusOK)
	h, err := registry(t).NewEffectHandler("webhook", map[string]any{"url": def.URL})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Kinds()) != 1 || h.Kinds()[0] != EffectPost {
		t.Fatalf("kinds = %v", h.Kinds())
	}
	ctx := context.Background()

	// Explicit url and payload.
	err = h.Apply(ctx, core.Effect{Key: "e1", Kind: EffectPost, Args: map[string]any{
		"url":     custom.URL,
		"payload": map[string]any{"msg": "Bearer abc.def", "list": []any{"xoxb-1-2", 3.0}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(*customGot) != 1 || len(*defGot) != 0 {
		t.Fatalf("custom=%d default=%d requests", len(*customGot), len(*defGot))
	}
	body := (*customGot)[0].body
	if body["msg"] != "Bearer [REDACTED]" || body["list"].([]any)[0] != "xoxb-[REDACTED]" || body["list"].([]any)[1] != 3.0 {
		t.Fatalf("payload = %v", body)
	}

	// Default url; the args themselves become the payload.
	err = h.Apply(ctx, core.Effect{Key: "e2", Kind: EffectPost, Args: map[string]any{"node": "build", "note": "perm:secret"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(*defGot) != 1 {
		t.Fatalf("default url got %d requests", len(*defGot))
	}
	if b := (*defGot)[0].body; b["node"] != "build" || b["note"] != "perm:[REDACTED]" || len(b) != 2 {
		t.Fatalf("args payload = %v", b)
	}
}

func TestEffectHandlerErrors(t *testing.T) {
	srv, _ := endpoint(t, http.StatusBadGateway)
	h, err := registry(t).NewEffectHandler("webhook", map[string]any{"url": srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Apply(context.Background(), core.Effect{Kind: EffectPost}); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("err = %v, want 502", err)
	}
	bare, _ := registry(t).NewEffectHandler("webhook", nil)
	if err := bare.Apply(context.Background(), core.Effect{Kind: EffectPost}); err == nil {
		t.Fatal("missing url accepted")
	}
}
