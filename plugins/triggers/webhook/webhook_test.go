package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

// webhooks builds a definition whose factory.yaml declares the given `webhooks` section.
func webhooks(section map[string]any) core.Definition {
	return core.Definition{Factory: core.FactoryConfig{Config: map[string]any{"webhooks": section}}}
}

func testDef() core.Definition {
	return webhooks(map[string]any{
		"deploy": map[string]any{"api_key_env": "DEPLOY_KEY"},
		"open":   map[string]any{"path": "hooks/open"},
		"nokey":  map[string]any{"api_key_env": "UNSET_KEY"},
	})
}

type recorder struct {
	mu     sync.Mutex
	events []core.Event
	fail   error // when set, emit stores nothing and returns it
}

func (r *recorder) emit(ev core.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	r.events = append(r.events, ev)
	return nil
}

func send(t *testing.T, h http.Handler, method, path, auth, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func handler(t *testing.T, rec *recorder) http.Handler {
	t.Helper()
	env := map[string]string{"DEPLOY_KEY": "s3cret"}
	h, err := NewHandler(testDef(), func(k string) string { return env[k] }, rec.emit)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestDuplicateWebhookPathRejected(t *testing.T) {
	def := webhooks(map[string]any{
		"a": map[string]any{"path": "/hooks/shared"},
		"b": map[string]any{"path": "hooks/shared"},
	})
	if _, err := NewHandler(def, nil, func(core.Event) error { return nil }); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("expected duplicate path collision error, got %v", err)
	}
}

func TestWebhookReplies503WhenEventNotStored(t *testing.T) {
	rec := &recorder{fail: errors.New("journal busy")}
	h := handler(t, rec)
	resp := send(t, h, http.MethodPost, "/events/deploy", "ApiKey s3cret", `{"task_id":"SF-12"}`)
	if resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503: %s", resp.Code, resp.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil || body["error"] == nil || body["status"] != nil {
		t.Fatalf("body %q: want a JSON error and no acceptance", resp.Body)
	}
	rec.fail = nil
	if resp := send(t, h, http.MethodPost, "/events/deploy", "ApiKey s3cret", `{"task_id":"SF-12"}`); resp.Code != http.StatusAccepted || len(rec.events) != 1 {
		t.Fatalf("retry status %d, events %d", resp.Code, len(rec.events))
	}
}

func TestAcceptedWebhookEmitsEvent(t *testing.T) {
	rec := &recorder{}
	resp := send(t, handler(t, rec), http.MethodPost, "/events/deploy", "ApiKey s3cret",
		`{"task_id":"SF-12","tracker":"youtrack","environment":"prod","extra":{"n":1}}`)
	if resp.Code != http.StatusAccepted {
		t.Fatalf("status %d: %s", resp.Code, resp.Body)
	}
	if len(rec.events) != 1 {
		t.Fatalf("got %d events", len(rec.events))
	}
	ev := rec.events[0]
	if ev.Kind != triggerkit.EventWebhook || ev.Environment != "prod" || ev.Task != (core.TaskRef{Tracker: "youtrack", ID: "SF-12"}) ||
		ev.Data["webhook"] != "deploy" || !strings.HasPrefix(ev.Key, "webhook:deploy:") || ev.At.IsZero() {
		t.Fatalf("event = %+v", ev)
	}
	payload := ev.Data["payload"].(map[string]any)
	if payload["extra"].(map[string]any)["n"] != 1.0 || payload["task_id"] != "SF-12" {
		t.Fatalf("payload not kept whole: %+v", payload)
	}
	var body map[string]string
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["status"] != "accepted" || body["webhook"] != "deploy" || body["event_key"] != ev.Key {
		t.Fatalf("response = %v", body)
	}
}

func TestCustomPathAndEmptyBody(t *testing.T) {
	rec := &recorder{}
	h := handler(t, rec)
	if resp := send(t, h, http.MethodPost, "/hooks/open", "", ""); resp.Code != http.StatusAccepted {
		t.Fatalf("custom path status %d: %s", resp.Code, resp.Body)
	}
	if resp := send(t, h, http.MethodPost, "/events/open", "", ""); resp.Code != http.StatusNotFound {
		t.Fatalf("default path of a custom-path webhook: status %d", resp.Code)
	}
	if len(rec.events) != 1 || rec.events[0].Data["payload"] != nil || rec.events[0].Data["webhook"] != "open" {
		t.Fatalf("events = %+v", rec.events)
	}
}

func TestRejectedRequestsEmitNothing(t *testing.T) {
	rec := &recorder{}
	h := handler(t, rec)
	for _, c := range []struct {
		name, method, path, auth, body string
		want                           int
	}{
		{"missing key", http.MethodPost, "/events/deploy", "", "{}", http.StatusUnauthorized},
		{"wrong key", http.MethodPost, "/events/deploy", "ApiKey nope", "{}", http.StatusUnauthorized},
		{"bearer scheme", http.MethodPost, "/events/deploy", "Bearer s3cret", "{}", http.StatusUnauthorized},
		{"key env unset", http.MethodPost, "/events/nokey", "ApiKey x", "{}", http.StatusServiceUnavailable},
		{"unknown webhook", http.MethodPost, "/events/nope", "", "{}", http.StatusNotFound},
		{"not POST", http.MethodGet, "/hooks/open", "", "", http.StatusMethodNotAllowed},
		{"bad JSON", http.MethodPost, "/hooks/open", "", "{not json", http.StatusBadRequest},
		{"oversized", http.MethodPost, "/hooks/open", "", `"` + strings.Repeat("a", MaxBody) + `"`, http.StatusRequestEntityTooLarge},
	} {
		if resp := send(t, h, c.method, c.path, c.auth, c.body); resp.Code != c.want {
			t.Errorf("%s: status %d, want %d", c.name, resp.Code, c.want)
		}
	}
	if len(rec.events) != 0 {
		t.Fatalf("rejected requests emitted %+v", rec.events)
	}
}

func TestRunServesAndShutsDown(t *testing.T) {
	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil {
		t.Fatal(err)
	}
	fn, ok := core.LookupEventSource(r, "webhook")
	if !ok {
		t.Fatal("webhook source not registered")
	}
	lines := make(chan string, 1)
	defer func(prev func(string, ...any)) { logf = prev }(logf)
	logf = func(f string, a ...any) { lines <- fmt.Sprintf(f, a...) }
	src, err := fn(testDef(), map[string]any{"listen_addr": "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- src.Run(ctx, rec.emit) }()

	// The random port is only discoverable from the log line.
	url, ok := strings.CutPrefix(<-lines, "webhook listening on ")
	if !ok || strings.HasSuffix(url, ":0") {
		t.Fatalf("listen log = %q", url)
	}
	resp, err := http.Post(url+"/hooks/open", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d", resp.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.events) != 1 {
		t.Fatalf("got %d events", len(rec.events))
	}
}

func TestRunWithoutWebhooksIsNoop(t *testing.T) {
	s := &Server{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.Run(ctx, func(core.Event) error { return nil }); err != nil || ctx.Err() == nil {
		t.Fatalf("Run = %v before ctx ended: %v", err, ctx.Err())
	}
}
