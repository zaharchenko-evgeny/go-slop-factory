// Package logjsonl appends redacted log.put effects to a JSON Lines file.
package logjsonl

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/logs"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
)

//go:embed doc.md
var docMD string

// EffectLogPut is the run-log effect kind handled by log sinks.
const EffectLogPut = logs.EffectLogPut

// Plugin registers the "jsonl" effect handler for log.put.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "effects-jsonl" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterEffectSpec(core.EffectSpec{Kind: EffectLogPut, DefaultTarget: "task", Optional: true})
	r.RegisterEffectHandler("jsonl", New)
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindEffectHandler, Name: "jsonl", ConfigPath: "factory.yaml: logs",
		Summary: "Log sink: appends redacted log.put records to a JSON Lines file.",
		Doc:     docMD,
	})
	return nil
}

type handler struct {
	name string
	path string
	w    io.Writer // when set, records go here instead of the file
	mu   sync.Mutex
}

// New builds the handler. cfg["writer"] (an io.Writer) wins, then cfg["path"]; with neither,
// records go to runs.jsonl under $FACTORY_STATE (the temp dir when unset).
func New(name string, cfg map[string]any) (core.EffectHandler, error) {
	if w, ok := cfg["writer"].(io.Writer); ok {
		return &handler{name: name, w: w}, nil
	}
	path, _ := cfg["path"].(string)
	if path == "" {
		dir := os.Getenv("FACTORY_STATE")
		if dir == "" {
			dir = os.TempDir()
		}
		path = filepath.Join(dir, "runs.jsonl")
	}
	return &handler{name: name, path: path}, nil
}

func (h *handler) Name() string    { return h.name }
func (h *handler) Kinds() []string { return []string{EffectLogPut} }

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
	if h.w != nil {
		if _, err := io.WriteString(h.w, line); err != nil {
			return fmt.Errorf("write log record: %w", err)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(h.path), 0o755); err != nil {
		return fmt.Errorf("create log dir: %w", err)
	}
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
