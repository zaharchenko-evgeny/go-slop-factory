// Package tui provides an interactive terminal dashboard for observing and
// interacting with a running or deployed factory.
package tui

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
)

const defaultLogCapacity = 500

// LogBuffer is a thread-safe ring buffer of recent daemon log lines.
type LogBuffer struct {
	mu       sync.Mutex
	cap      int
	lines    []string
	revision uint64
}

// NewLogBuffer creates a LogBuffer retaining up to capacity lines.
func NewLogBuffer(capacity int) *LogBuffer {
	if capacity <= 0 {
		capacity = defaultLogCapacity
	}
	return &LogBuffer{cap: capacity}
}

// Append adds one formatted line to the buffer.
func (b *LogBuffer) Append(line string) {
	if b == nil {
		return
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, part := range strings.Split(line, "\n") {
		b.lines = append(b.lines, part)
		if len(b.lines) > b.cap {
			b.lines = b.lines[len(b.lines)-b.cap:]
		}
	}
	b.revision++
}

// Snapshot returns a copy of all buffered lines and the current revision counter.
func (b *LogBuffer) Snapshot() ([]string, uint64) {
	if b == nil {
		return nil, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.lines))
	copy(out, b.lines)
	return out, b.revision
}

// InstallSlogCapture redirects slog.Default into buf while the TUI owns the screen
// and returns a restore function that reinstates the previous logger.
func InstallSlogCapture(buf *LogBuffer) func() {
	prev := slog.Default()
	slog.SetDefault(slog.New(&bufferHandler{buf: buf}))
	return func() {
		slog.SetDefault(prev)
	}
}

type bufferHandler struct {
	buf   *LogBuffer
	attrs []slog.Attr
	group string
}

func (h *bufferHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (h *bufferHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	if !r.Time.IsZero() {
		b.WriteString(r.Time.Format("15:04:05"))
		b.WriteByte(' ')
	}
	b.WriteString(r.Level.String())
	b.WriteByte(' ')
	b.WriteString(r.Message)
	for _, a := range h.attrs {
		writeAttr(&b, h.group, a)
	}
	r.Attrs(func(a slog.Attr) bool {
		writeAttr(&b, h.group, a)
		return true
	})
	h.buf.Append(b.String())
	return nil
}

func (h *bufferHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := make([]slog.Attr, 0, len(h.attrs)+len(attrs))
	next = append(next, h.attrs...)
	next = append(next, attrs...)
	return &bufferHandler{buf: h.buf, attrs: next, group: h.group}
}

func (h *bufferHandler) WithGroup(name string) slog.Handler {
	g := name
	if h.group != "" && name != "" {
		g = h.group + "." + name
	}
	return &bufferHandler{buf: h.buf, attrs: h.attrs, group: g}
}

func writeAttr(b *strings.Builder, group string, a slog.Attr) {
	if a.Equal(slog.Attr{}) {
		return
	}
	key := a.Key
	if group != "" {
		key = group + "." + key
	}
	fmt.Fprintf(b, " %s=%v", key, a.Value.Resolve())
}
