// Package logjsonl appends redacted log.put effects to a JSON Lines file.
package logjsonl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
)

// Plugin registers the "jsonl" effect handler for log.put.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "effects-jsonl" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterEffectHandler("jsonl", New)
	return nil
}

type handler struct {
	name string
	path string
	mu   sync.Mutex
}

// New builds the handler from cfg["path"], the file to append records to.
func New(name string, cfg map[string]any) (core.EffectHandler, error) {
	path, _ := cfg["path"].(string)
	if path == "" {
		return nil, fmt.Errorf("effect handler %q: path is required", name)
	}
	return &handler{name: name, path: path}, nil
}

func (h *handler) Name() string    { return h.name }
func (h *handler) Kinds() []string { return []string{core.EffectLogPut} }

// Apply appends one redacted JSON object per effect.
func (h *handler) Apply(_ context.Context, eff core.Effect) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	rec := map[string]any{
		"at":     time.Now().UTC().Format(time.RFC3339Nano),
		"key":    eff.Key,
		"kind":   eff.Kind,
		"target": eff.Target,
		"args":   eff.Args,
	}
	if err := enc.Encode(rec); err != nil {
		return fmt.Errorf("encode log record: %w", err)
	}
	line := redact.String(buf.String())

	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := os.OpenFile(h.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}
	if _, err := f.WriteString(line); err != nil {
		_ = f.Close()
		return fmt.Errorf("write log record: %w", err)
	}
	return f.Close()
}
