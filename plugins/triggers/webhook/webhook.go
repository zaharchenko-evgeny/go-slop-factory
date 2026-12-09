// Package webhook serves the Air Gateway webhook trigger contract and emits webhook events.
package webhook

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

//go:embed doc.md
var docMD string

// MaxBody caps an accepted request body.
const MaxBody = 1 << 20

// logf is the logger of servers built by the plugin; tests replace it.
var logf = log.Printf

// Plugin registers the "webhook" event source.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "trigger-webhook" }

func (plugin) Register(r *core.Registry) error {
	core.RegisterEventSource(r, "webhook", func(def core.Definition, cfg map[string]any) (core.EventSource, error) {
		addr, _ := cfg["listen_addr"].(string)
		return &Server{def: def, addr: addr, getenv: os.Getenv, logf: logf}, nil
	})
	core.RegisterEventProducer(r, "webhook", func(def core.Definition, _ string, extra map[string]any) []string {
		if addr, _ := extra["listen_addr"].(string); addr != "" {
			return []string{triggerkit.EventWebhook}
		}
		if hooks, err := triggerkit.Webhooks(def); err == nil && len(hooks) > 0 {
			return []string{triggerkit.EventWebhook}
		}
		return nil
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindEventSource, Name: "webhook", ConfigPath: "factory.yaml: webhooks.<name>",
		Summary: "Serves declared inbound webhooks and emits webhook events.",
		Doc:     docMD,
	})
	return nil
}

// Server listens for declared webhooks and emits one triggerkit.EventWebhook per accepted request.
type Server struct {
	def    core.Definition
	addr   string
	getenv func(string) string
	logf   func(string, ...any)
}

func (s *Server) Name() string { return "webhook" }

// Run serves until ctx ends, then shuts down gracefully. Without webhooks or listen_addr it only waits.
func (s *Server) Run(ctx context.Context, emit func(core.Event) error) error {
	addr := s.addr
	if addr == "" {
		hooks, err := triggerkit.Webhooks(s.def)
		if err != nil {
			return err
		}
		if len(hooks) == 0 {
			<-ctx.Done()
			return nil
		}
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("webhook listen %s: %w", addr, err)
	}
	if s.logf != nil {
		s.logf("webhook listening on http://%s", ln.Addr().String())
	}
	h, err := NewHandler(s.def, s.getenv, emit)
	if err != nil {
		return fmt.Errorf("webhook routes: %w", err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return fmt.Errorf("webhook serve: %w", err)
	case <-ctx.Done():
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		return fmt.Errorf("webhook shutdown: %w", err)
	}
	return nil
}

func buildRoutes(hooks map[string]triggerkit.WebhookConfig) (map[string]string, error) {
	routes := map[string]string{}
	for name, cfg := range hooks {
		path := "/events/" + name
		if cfg.Path != "" {
			path = "/" + strings.TrimPrefix(cfg.Path, "/")
		}
		if prev, dup := routes[path]; dup {
			return nil, fmt.Errorf("webhook %q path %q collides with %q", name, path, prev)
		}
		routes[path] = name
	}
	return routes, nil
}

// NewHandler serves POST /events/{name} (or triggerkit.WebhookConfig.Path) for every webhook in def.
// emit is called from request goroutines and must be safe for concurrent use. A request whose emit
// fails gets 503 and is not acknowledged, so the sender can retry.
func NewHandler(def core.Definition, getenv func(string) string, emit func(core.Event) error) (http.Handler, error) {
	hooks, err := triggerkit.Webhooks(def)
	if err != nil {
		return nil, err
	}
	routes, err := buildRoutes(hooks)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := routes[r.URL.Path]
		if !ok {
			reply(w, http.StatusNotFound, map[string]any{"error": "unknown webhook"})
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			reply(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		if env := hooks[name].APIKeyEnv; env != "" {
			want := getenv(env)
			if want == "" {
				reply(w, http.StatusServiceUnavailable, map[string]any{"error": "webhook api key is not configured"})
				return
			}
			got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "ApiKey ")
			if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
				reply(w, http.StatusUnauthorized, map[string]any{"error": "invalid api key"})
				return
			}
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				reply(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "body exceeds 1 MiB"})
				return
			}
			reply(w, http.StatusBadRequest, map[string]any{"error": "read body"})
			return
		}
		var payload any
		if len(strings.TrimSpace(string(body))) > 0 {
			if err := json.Unmarshal(body, &payload); err != nil {
				reply(w, http.StatusBadRequest, map[string]any{"error": "invalid JSON body"})
				return
			}
		}
		now, sum := time.Now(), sha256.Sum256(body)
		// Nanoseconds plus a body digest keep repeated deliveries distinct.
		key := core.EffectKey("webhook", name, fmt.Sprintf("%d-%x", now.UnixNano(), sum[:4]))
		ev := triggerkit.ParseWebhookEvent(name, payload, key, now)
		if err := emit(ev); err != nil {
			reply(w, http.StatusServiceUnavailable, map[string]any{"error": "event not stored, retry later"})
			return
		}
		reply(w, http.StatusAccepted, map[string]any{"status": "accepted", "webhook": name, "event_key": ev.Key})
	}), nil
}

func reply(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
