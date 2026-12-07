// Package logair appends redacted Air run metadata and URLs to a text log.
package logair

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
)

// Plugin registers the "air" effect handler for log.put.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "effects-air" }

func (plugin) Register(r *core.Registry) error {
	r.RegisterEffectHandler("air", New)
	return nil
}

type handler struct {
	name string
	path string
	mu   sync.Mutex
}

// New builds the handler from cfg["path"], the text file to append records to.
func New(name string, cfg map[string]any) (core.EffectHandler, error) {
	path, _ := cfg["path"].(string)
	if path == "" {
		return nil, fmt.Errorf("effect handler %q: path is required", name)
	}
	return &handler{name: name, path: path}, nil
}

func (h *handler) Name() string    { return h.name }
func (h *handler) Kinds() []string { return []string{core.EffectLogPut} }

// Apply appends one line: timestamp, effect key and kind, then sorted key=value pairs.
// Keys ending in "url" lose their query string, so signed links never reach the log.
func (h *handler) Apply(_ context.Context, eff core.Effect) error {
	keys := make([]string, 0, len(eff.Args))
	for k := range eff.Args {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	fmt.Fprintf(&b, "%s key=%q kind=%s", time.Now().UTC().Format(time.RFC3339), eff.Key, eff.Kind)
	for _, k := range keys {
		v := fmt.Sprint(eff.Args[k])
		if strings.HasSuffix(strings.ToLower(k), "url") {
			v = redact.URL(v)
		} else {
			v = redact.String(v)
		}
		fmt.Fprintf(&b, " %s=%q", k, v)
	}
	b.WriteByte('\n')

	h.mu.Lock()
	defer h.mu.Unlock()
	f, err := os.OpenFile(h.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open air log: %w", err)
	}
	if _, err := f.WriteString(b.String()); err != nil {
		_ = f.Close()
		return fmt.Errorf("write air log: %w", err)
	}
	return f.Close()
}
